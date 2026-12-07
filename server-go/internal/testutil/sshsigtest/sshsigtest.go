// Package sshsigtest signs the way `ssh-keygen -Y sign` does, for tests that
// need a proof of possession of an SSH key.
package sshsigtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/base64"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

const magic = "SSHSIG"

// NewKey makes a fresh ed25519 key and its authorized_keys line.
func NewKey(t testing.TB) (ssh.Signer, string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return signer, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// Sign returns the armored SSHSIG of message under namespace.
func Sign(t testing.TB, signer ssh.Signer, namespace string, message []byte) string {
	t.Helper()
	digest := sha512.Sum512(message)
	signed := append([]byte(magic), ssh.Marshal(struct {
		Namespace, Reserved, HashAlgo string
		Digest                        []byte
	}{namespace, "", "sha512", digest[:]})...)
	signature, err := signer.Sign(rand.Reader, signed)
	if err != nil {
		t.Fatal(err)
	}
	wire := ssh.Marshal(struct {
		Format string
		Blob   []byte
	}{signature.Format, signature.Blob})
	blob := append([]byte(magic), ssh.Marshal(struct {
		Version                       uint32
		PublicKey                     []byte
		Namespace, Reserved, HashAlgo string
		Signature                     []byte
	}{1, signer.PublicKey().Marshal(), namespace, "", "sha512", wire})...)
	return "-----BEGIN SSH SIGNATURE-----\n" + base64.StdEncoding.EncodeToString(blob) + "\n-----END SSH SIGNATURE-----\n"
}
