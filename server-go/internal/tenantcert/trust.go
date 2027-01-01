package tenantcert

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"
)

// TrustYears is how long the copy of a cluster's authority that apps and read replicas get stays valid.
const TrustYears = 10

// keptYears is how long a kept copy must still be valid to be left as it is.
const keptYears = 1

// Vouches reports whether kept is a copy of this authority that lasts: the same name and key, with more than a year
// left. A copy that cannot be read does not; an authority that cannot be used is ErrInvalidCA.
func Vouches(kept []byte, ca CA, now time.Time) (bool, error) {
	cert, key, err := parseCA(ca)
	if err != nil {
		return false, err
	}
	own, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil || !bytes.Equal(own, cert.RawSubjectPublicKeyInfo) {
		return false, ErrInvalidCA
	}
	block, _ := pem.Decode(kept)
	if block == nil {
		return false, nil
	}
	held, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return false, nil // one to replace, not a failure
	}
	return bytes.Equal(held.RawSubjectPublicKeyInfo, own) && bytes.Equal(held.RawSubject, cert.RawSubject) &&
		held.NotAfter.After(now.AddDate(keptYears, 0, 0)), nil
}

// LongLivedCA is the cluster's authority as an app or a read replica can keep it: the same name and key, valid for TrustYears.
// The operator renews its own certificate every few months with the same key, so a copy of that one
// ends under an app that keeps running, and this one goes on vouching for every later server certificate.
// It returns the certificate alone, never the key.
func LongLivedCA(ca CA, now time.Time) ([]byte, error) {
	cert, key, err := parseCA(ca)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	kept := *cert
	kept.SerialNumber = serial
	kept.NotBefore, kept.NotAfter = now.Add(-backdate), now.AddDate(TrustYears, 0, 0)
	// A key that is not the certificate's is refused here.
	der, err := x509.CreateCertificate(rand.Reader, &kept, &kept, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidCA, err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), nil
}
