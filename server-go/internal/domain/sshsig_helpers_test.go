package domain

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"math/big"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

const (
	hashSHA256 = "sha256"
	hashSHA512 = "sha512"
)

type sigOptions struct {
	magic     string
	version   uint32
	namespace string
	reserved  string
	hash      string
	embedded  []byte
	signature []byte
	message   []byte
}

func defaultSigOptions(pub ssh.PublicKey, message []byte) sigOptions {
	return sigOptions{
		magic:     "SSHSIG",
		version:   1,
		namespace: SSHKeyAddNamespace,
		hash:      hashSHA512,
		embedded:  pub.Marshal(),
		message:   message,
	}
}

func digestFor(t testing.TB, hash string, message []byte) []byte {
	t.Helper()
	switch hash {
	case hashSHA256:
		sum := sha256.Sum256(message)
		return sum[:]
	case hashSHA512:
		sum := sha512.Sum512(message)
		return sum[:]
	}
	return rawDigest(hash, message)
}

func sshsigSignedData(t testing.TB, opts sigOptions) []byte {
	t.Helper()
	data := []byte("SSHSIG")
	data = append(data, ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Digest                    []byte
	}{opts.namespace, opts.reserved, opts.hash, digestFor(t, opts.hash, opts.message)})...)
	return data
}

func wireSignature(sig *ssh.Signature) []byte {
	wire := ssh.Marshal(struct {
		Format string
		Blob   []byte
	}{sig.Format, sig.Blob})
	return append(wire, sig.Rest...)
}

func armor(blob []byte) string {
	encoded := base64.StdEncoding.EncodeToString(blob)
	var lines []string
	for len(encoded) > 70 {
		lines = append(lines, encoded[:70])
		encoded = encoded[70:]
	}
	lines = append(lines, encoded)
	return "-----BEGIN SSH SIGNATURE-----\n" + strings.Join(lines, "\n") + "\n-----END SSH SIGNATURE-----\n"
}

func assembleSSHSIG(opts sigOptions) []byte {
	blob := []byte(opts.magic)
	return append(blob, ssh.Marshal(struct {
		Version                   uint32
		PublicKey                 []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}{opts.version, opts.embedded, opts.namespace, opts.reserved, opts.hash, opts.signature})...)
}

func sshsigBlob(t testing.TB, signer ssh.Signer, algorithm string, opts sigOptions) []byte {
	t.Helper()
	if opts.signature == nil {
		data := sshsigSignedData(t, opts)
		var sig *ssh.Signature
		var err error
		if algorithmSigner, ok := signer.(ssh.AlgorithmSigner); ok && algorithm != "" {
			sig, err = algorithmSigner.SignWithAlgorithm(rand.Reader, data, algorithm)
		} else {
			sig, err = signer.Sign(rand.Reader, data)
		}
		if err != nil {
			t.Fatal(err)
		}
		opts.signature = wireSignature(sig)
	}
	return assembleSSHSIG(opts)
}

func sshsigWith(t testing.TB, signer ssh.Signer, algorithm string, opts sigOptions) string {
	t.Helper()
	return armor(sshsigBlob(t, signer, algorithm, opts))
}

func signSSHSIG(t testing.TB, signer ssh.Signer, algorithm string, message []byte) string {
	t.Helper()
	return sshsigWith(t, signer, algorithm, defaultSigOptions(signer.PublicKey(), message))
}

func signSKEd25519SSHSIG(t testing.TB, pub ssh.PublicKey, priv ed25519.PrivateKey, flags byte, message []byte) string {
	t.Helper()
	opts := defaultSigOptions(pub, message)
	signed := sha256.Sum256(sshsigSignedData(t, opts))
	application := sha256.Sum256([]byte(skApplication))
	counter := uint32(7)
	original := append([]byte{}, application[:]...)
	original = append(original, flags, byte(counter>>24), byte(counter>>16), byte(counter>>8), byte(counter))
	original = append(original, signed[:]...)
	sig := &ssh.Signature{
		Format: typeSKEd25519,
		Blob:   ed25519.Sign(priv, original),
		Rest:   []byte{flags, 0, 0, 0, byte(counter)},
	}
	opts.signature = wireSignature(sig)
	return armor(assembleSSHSIG(opts))
}

func rawDigest(hash string, message []byte) []byte {
	switch hash {
	case "sha1":
		sum := sha1.Sum(message)
		return sum[:]
	case "md5":
		sum := md5.Sum(message)
		return sum[:]
	}
	return message
}

func signSKECDSASSHSIG(t testing.TB, pub ssh.PublicKey, priv *ecdsa.PrivateKey, flags byte, message []byte) string {
	t.Helper()
	opts := defaultSigOptions(pub, message)
	signed := sha256.Sum256(sshsigSignedData(t, opts))
	application := sha256.Sum256([]byte(skApplication))
	original := append([]byte{}, application[:]...)
	original = append(original, flags, 0, 0, 0, 9)
	original = append(original, signed[:]...)
	digest := sha256.Sum256(original)
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := &ssh.Signature{
		Format: typeSKECDSA,
		Blob:   ssh.Marshal(struct{ R, S *big.Int }{r, s}),
		Rest:   []byte{flags, 0, 0, 0, 9},
	}
	opts.signature = wireSignature(sig)
	return armor(assembleSSHSIG(opts))
}
