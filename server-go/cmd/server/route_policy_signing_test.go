package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// policySigningVault serves one secret: the EC public key the function JWT
// gate verifies end-user tokens against.
func policySigningVault(t *testing.T) vaultclient.VaultClient {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&policySigningKey(t).PublicKey)
	if err != nil {
		t.Fatalf("marshal signing key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	return &signingKeyVault{pem: string(pemBytes)}
}

// policySigningKey is the one key the matrix signs end-user tokens with and
// the function JWT gate verifies them against.
func policySigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	policySigningKeyOnce.Do(func() {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate signing key: %v", err)
		}
		policySigningKeyPair = key
	})
	return policySigningKeyPair
}
