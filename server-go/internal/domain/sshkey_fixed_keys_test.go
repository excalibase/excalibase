package domain

import (
	"crypto/ed25519"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Fixed test-only keys so fuzz seeds verify in every worker process.
const fixedRSATestKeyPEM = `-----BEGIN PRIVATE KEY-----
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
CxS5PzJ3+/v5xP/qpPvfKwM=
-----END PRIVATE KEY-----
`

func fixedEd25519Signer(t testing.TB) ssh.Signer {
	t.Helper()
	seed := []byte("excalibase-fuzz-ed25519-seed-001")
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func fixedRSASigner(t testing.TB) ssh.Signer {
	t.Helper()
	signer, err := ssh.ParsePrivateKey([]byte(fixedRSATestKeyPEM))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func fixedSKEd25519Key(t testing.TB) (ssh.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	priv := ed25519.NewKeyFromSeed([]byte("excalibase-fuzz-sk-seed-00000001"))
	blob := ssh.Marshal(struct {
		Name        string
		KeyBytes    []byte
		Application string
	}{typeSKEd25519, priv.Public().(ed25519.PublicKey), skApplication})
	parsed, err := ssh.ParsePublicKey(blob)
	if err != nil {
		t.Fatal(err)
	}
	return parsed, priv
}
