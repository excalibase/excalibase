package tenantcert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"
)

const databaseHost = "proj-a-postgres-rw.org-proj-a.svc.cluster.local"

// serverCertificate is one the operator signs for the database at the given moment.
func serverCertificate(t *testing.T, ca CA, at time.Time) *x509.Certificate {
	t.Helper()
	caCert, caKey, err := parseCA(ca)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(at.Unix()), DNSNames: []string{databaseHost},
		NotBefore: at.Add(-time.Hour), NotAfter: at.Add(Validity), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// renewed is the authority after the operator renewed it: the same key under a new certificate.
func renewed(t *testing.T, ca CA, at time.Time) CA {
	t.Helper()
	cert, key, err := parseCA(ca)
	if err != nil {
		t.Fatal(err)
	}
	next := *cert
	next.SerialNumber, next.NotBefore, next.NotAfter = big.NewInt(2), at.Add(-time.Hour), at.Add(Validity)
	der, err := x509.CreateCertificate(rand.Reader, &next, &next, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return CA{CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), KeyPEM: ca.KeyPEM}
}

func verifyWith(t *testing.T, trusted []byte, server *x509.Certificate, host string, at time.Time) error {
	t.Helper()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trusted) {
		t.Fatal("no certificate to trust")
	}
	_, err := server.Verify(x509.VerifyOptions{Roots: roots, DNSName: host, CurrentTime: at})
	return err
}

func TestLongLivedCAOutlivesTheOperatorsRenewals(t *testing.T) {
	ca := cnpgStyleCA(t)
	kept, err := LongLivedCA(ca, now)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(100 * 24 * time.Hour)
	server := serverCertificate(t, renewed(t, ca, later), later)
	if err := verifyWith(t, kept, server, databaseHost, later); err != nil {
		t.Errorf("the kept authority no longer vouches for the database after a renewal: %v", err)
	}
	if err := verifyWith(t, ca.CertPEM, server, databaseHost, later); err == nil {
		t.Error("the operator's own certificate should have ended by then; this test proves nothing")
	}
	if got := parseCert(t, string(kept)).NotAfter; !got.Equal(now.AddDate(TrustYears, 0, 0)) {
		t.Errorf("valid until %s, want %d years", got, TrustYears)
	}
}

func TestLongLivedCAStillRefusesOtherServers(t *testing.T) {
	ca := cnpgStyleCA(t)
	kept, err := LongLivedCA(ca, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyWith(t, kept, serverCertificate(t, cnpgStyleCA(t), now), databaseHost, now); err == nil {
		t.Error("a server another authority of the same name signed was accepted")
	}
	if err := verifyWith(t, kept, serverCertificate(t, ca, now), "elsewhere.example.com", now); err == nil {
		t.Error("a server under another name was accepted")
	}
}

func TestLongLivedCAHoldsNoKeyAndRefusesABrokenAuthority(t *testing.T) {
	ca := cnpgStyleCA(t)
	kept, err := LongLivedCA(ca, now)
	if err != nil {
		t.Fatal(err)
	}
	if block, rest := pem.Decode(kept); block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		t.Error("the copy must be one certificate and nothing else")
	}
	for name, broken := range map[string]CA{
		"empty":             {},
		"no key":            {CertPEM: ca.CertPEM},
		"another one's key": {CertPEM: ca.CertPEM, KeyPEM: cnpgStyleCA(t).KeyPEM},
	} {
		if _, err := LongLivedCA(broken, now); !errors.Is(err, ErrInvalidCA) {
			t.Errorf("%s: %v, want ErrInvalidCA", name, err)
		}
	}
}

// A replica's copy is left alone only when it is of this very authority and lasts (EXC-1600).
func TestVouches(t *testing.T) {
	now := time.Now()
	ca := cnpgStyleCA(t)
	lasting, err := LongLivedCA(ca, now)
	if err != nil {
		t.Fatal(err)
	}
	sameNameOtherKey := cnpgStyleCA(t)
	foreign, err := LongLivedCA(sameNameOtherKey, now)
	if err != nil {
		t.Fatal(err)
	}
	garbled := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")})
	for name, c := range map[string]struct {
		kept []byte
		ca   CA
		at   time.Time
		want bool
		err  error
	}{
		"the lasting copy": {lasting, ca, now, true, nil},
		"the lasting copy after the operator renewed": {lasting, renewed(t, ca, now), now, true, nil},
		"the lasting copy in its ninth year":          {lasting, ca, now.AddDate(TrustYears-1, 0, -1), true, nil},
		"the lasting copy in its last year":           {lasting, ca, now.AddDate(TrustYears-1, 0, 1), false, nil},
		"the operator's own certificate":              {renewed(t, ca, now).CertPEM, ca, now, false, nil},
		"a copy of another key under the same name":   {foreign, ca, now, false, nil},
		"nothing":                       {nil, ca, now, false, nil},
		"a copy that cannot be read":    {garbled, ca, now, false, nil},
		"an authority without a key":    {lasting, CA{CertPEM: ca.CertPEM}, now, false, ErrInvalidCA},
		"an authority with another key": {lasting, CA{CertPEM: ca.CertPEM, KeyPEM: sameNameOtherKey.KeyPEM}, now, false, ErrInvalidCA},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Vouches(c.kept, c.ca, c.at)
			if got != c.want || !errors.Is(err, c.err) {
				t.Errorf("Vouches = %v, %v, want %v, %v", got, err, c.want, c.err)
			}
		})
	}
}
