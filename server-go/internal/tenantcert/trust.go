package tenantcert

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"
)

// TrustYears is how long the copy of a cluster's authority that apps get stays valid.
const TrustYears = 10

// LongLivedCA is the cluster's authority as an app can keep it: the same name and key, valid for TrustYears.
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
