package domain

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"reflect"
	"strings"

	"golang.org/x/crypto/ssh"
)

// SSHKeyAddNamespace is the one SSHSIG namespace accepted as proof that the
// user holds the private key being registered.
const SSHKeyAddNamespace = "excalibase-ssh-key-add"

// MaxSSHSignatureBytes caps an armored signature.
const MaxSSHSignatureBytes = 16 * 1024

// MinSSHChallengeBytes is the shortest challenge the verifier will accept.
const MinSSHChallengeBytes = 32

const (
	sshsigMagic      = "SSHSIG"
	sshsigHeader     = "-----BEGIN SSH SIGNATURE-----"
	sshsigFooter     = "-----END SSH SIGNATURE-----"
	sshsigHashSHA256 = "sha256"
	sshsigHashSHA512 = "sha512"
)

// ErrInvalidSSHSignature is every way a proof of possession can fail. The
// caller returns one uniform answer for all of them.
var ErrInvalidSSHSignature = errors.New("invalid ssh signature")

type sshsigBody struct {
	Version   uint32
	PublicKey []byte
	Namespace string
	Reserved  string
	HashAlgo  string
	Signature []byte
}

// VerifySSHKeyOwnership checks an armored SSHSIG (ssh-keygen -Y sign) over
// challenge: magic, version 1, the exact namespace, sha256 or sha512, the
// embedded key byte-equal to key, and a valid signature by that key. A SHA-1
// RSA signature is refused.
func VerifySSHKeyOwnership(armored string, challenge []byte, key ssh.PublicKey) error {
	if isNilSSHKey(key) || len(challenge) < MinSSHChallengeBytes || checkSSHKeyStrength(key) != nil {
		return ErrInvalidSSHSignature
	}
	blob, err := decodeSSHSigArmor(armored)
	if err != nil {
		return err
	}
	body, err := parseSSHSigBody(blob)
	if err != nil {
		return err
	}
	if body.Version != 1 || body.Reserved != "" || body.Namespace != SSHKeyAddNamespace || !bytes.Equal(body.PublicKey, key.Marshal()) {
		return ErrInvalidSSHSignature
	}
	digest, ok := sshsigDigest(body.HashAlgo, challenge)
	if !ok {
		return ErrInvalidSSHSignature
	}
	sig, err := parseSSHSignature(body.Signature)
	if err != nil || !sshsigFormatMatches(key, sig.Format) || (!isSecurityKeyType(key.Type()) && len(sig.Rest) != 0) {
		return ErrInvalidSSHSignature
	}
	signed := append([]byte(sshsigMagic), ssh.Marshal(struct {
		Namespace, Reserved, HashAlgo string
		Digest                        []byte
	}{body.Namespace, body.Reserved, body.HashAlgo, digest})...)
	if key.Verify(signed, sig) != nil {
		return ErrInvalidSSHSignature
	}
	return nil
}

func decodeSSHSigArmor(armored string) ([]byte, error) {
	if len(armored) == 0 || len(armored) > MaxSSHSignatureBytes {
		return nil, ErrInvalidSSHSignature
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(armored), "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != sshsigHeader || lines[len(lines)-1] != sshsigFooter {
		return nil, ErrInvalidSSHSignature
	}
	blob, err := base64.StdEncoding.DecodeString(strings.Join(lines[1:len(lines)-1], ""))
	if err != nil {
		return nil, ErrInvalidSSHSignature
	}
	return blob, nil
}

func parseSSHSigBody(blob []byte) (sshsigBody, error) {
	var body sshsigBody
	if !bytes.HasPrefix(blob, []byte(sshsigMagic)) {
		return body, ErrInvalidSSHSignature
	}
	if err := ssh.Unmarshal(blob[len(sshsigMagic):], &body); err != nil {
		return body, ErrInvalidSSHSignature
	}
	return body, nil
}

func parseSSHSignature(wire []byte) (*ssh.Signature, error) {
	var parsed struct {
		Format string
		Blob   []byte
		Rest   []byte `ssh:"rest"`
	}
	if err := ssh.Unmarshal(wire, &parsed); err != nil {
		return nil, ErrInvalidSSHSignature
	}
	return &ssh.Signature{Format: parsed.Format, Blob: parsed.Blob, Rest: parsed.Rest}, nil
}

func sshsigDigest(hashAlgo string, message []byte) ([]byte, bool) {
	switch hashAlgo {
	case sshsigHashSHA256:
		sum := sha256.Sum256(message)
		return sum[:], true
	case sshsigHashSHA512:
		sum := sha512.Sum512(message)
		return sum[:], true
	}
	return nil, false
}

func sshsigFormatMatches(key ssh.PublicKey, format string) bool {
	if key.Type() == ssh.KeyAlgoRSA {
		return format == ssh.KeyAlgoRSASHA256 || format == ssh.KeyAlgoRSASHA512
	}
	return format == key.Type()
}

func isNilSSHKey(key ssh.PublicKey) bool {
	if key == nil {
		return true
	}
	value := reflect.ValueOf(key)
	return value.Kind() == reflect.Pointer && value.IsNil()
}

func isSecurityKeyType(keyType string) bool {
	return keyType == ssh.KeyAlgoSKED25519 || keyType == ssh.KeyAlgoSKECDSA256
}
