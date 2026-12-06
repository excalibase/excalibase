package domain

import (
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"
)

// The SSH bastion (EXC-966) authenticates by public key only. These are the
// rules for which keys may be registered and how a registered key behaves.

// ErrInvalidSSHKey marks a key or key name that cannot be registered. The
// message never carries the submitted text.
var ErrInvalidSSHKey = errors.New("invalid ssh key")

// ErrSSHKeyLimit is a user already holding or adding as many keys as allowed.
var ErrSSHKeyLimit = errors.New("ssh key limit reached")

const (
	// MaxSSHPublicKeyBytes caps one submitted authorized_keys line.
	MaxSSHPublicKeyBytes = 8 * 1024
	// MaxSSHKeyNameRunes is the longest display name.
	MaxSSHKeyNameRunes = 64

	minSSHRSABits      = 3072
	maxSSHRSABits      = 8192
	minSSHRSAExponent  = 65537
	certificateSuffix  = "-cert-v01@openssh.com"
	wrapReasonFormat   = "%w: %s"
	reasonOneKey       = "expected exactly one key on one line"
	reasonNoOptions    = "authorized_keys options are not supported"
	reasonNoCerts      = "certificates are not supported"
	reasonKeyAlgorithm = "unsupported key algorithm"
	reasonRSASize      = "rsa keys need 3072 to 8192 bits"
)

// webauthn-sk-ecdsa-sha2-nistp256@openssh.com is deliberately absent: x/crypto
// cannot verify it, so such a key could never log in.
var acceptedSSHKeyTypes = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256,
	ssh.KeyAlgoECDSA384,
	ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoSKED25519,
	ssh.KeyAlgoSKECDSA256,
	ssh.KeyAlgoRSA,
}

var sshPublicKeyAuthAlgorithms = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256,
	ssh.KeyAlgoECDSA384,
	ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoSKED25519,
	ssh.KeyAlgoSKECDSA256,
	ssh.KeyAlgoRSASHA256,
	ssh.KeyAlgoRSASHA512,
}

// ParsedSSHKey is a registered-key candidate in canonical form.
type ParsedSSHKey struct {
	Algorithm   string
	PublicKey   string
	Fingerprint string
	Key         ssh.PublicKey
}

func invalidSSHKey(reason string) error {
	return fmt.Errorf(wrapReasonFormat, ErrInvalidSSHKey, reason)
}

// ParseSSHPublicKey reads one authorized_keys line. It refuses options,
// certificates, DSA, short RSA, several keys and anything over the size cap;
// the comment is dropped.
func ParseSSHPublicKey(line string) (ParsedSSHKey, error) {
	if len(line) > MaxSSHPublicKeyBytes {
		return ParsedSSHKey{}, invalidSSHKey("key is too long")
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return ParsedSSHKey{}, invalidSSHKey(reasonOneKey)
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(trimmed))
	if err != nil {
		return ParsedSSHKey{}, invalidSSHKey("not a public key")
	}
	if len(options) > 0 {
		return ParsedSSHKey{}, invalidSSHKey(reasonNoOptions)
	}
	if len(strings.TrimSpace(string(rest))) > 0 {
		return ParsedSSHKey{}, invalidSSHKey(reasonOneKey)
	}
	if err := checkSSHKeyStrength(key); err != nil {
		return ParsedSSHKey{}, err
	}
	return ParsedSSHKey{
		Algorithm:   key.Type(),
		PublicKey:   base64.StdEncoding.EncodeToString(key.Marshal()),
		Fingerprint: ssh.FingerprintSHA256(key),
		Key:         key,
	}, nil
}

func checkSSHKeyStrength(key ssh.PublicKey) error {
	if _, isCertificate := key.(*ssh.Certificate); isCertificate || strings.HasSuffix(key.Type(), certificateSuffix) {
		return invalidSSHKey(reasonNoCerts)
	}
	if !slices.Contains(acceptedSSHKeyTypes, key.Type()) {
		return invalidSSHKey(reasonKeyAlgorithm)
	}
	if key.Type() != ssh.KeyAlgoRSA {
		return nil
	}
	crypto, ok := key.(ssh.CryptoPublicKey)
	if !ok {
		return invalidSSHKey(reasonKeyAlgorithm)
	}
	rsaKey, ok := crypto.CryptoPublicKey().(*rsa.PublicKey)
	if !ok || rsaKey.N.BitLen() < minSSHRSABits || rsaKey.N.BitLen() > maxSSHRSABits || rsaKey.E < minSSHRSAExponent || rsaKey.E%2 == 0 {
		return invalidSSHKey(reasonRSASize)
	}
	return nil
}

// ValidateSSHKeyName trims a display name and refuses an empty, over-long or
// control-character name.
func ValidateSSHKeyName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	count := utf8.RuneCountInString(trimmed)
	if count == 0 || count > MaxSSHKeyNameRunes || !utf8.ValidString(trimmed) {
		return "", invalidSSHKey("name must be 1 to 64 characters")
	}
	if strings.IndexFunc(trimmed, isHiddenNameRune) >= 0 {
		return "", invalidSSHKey("name has control or invisible characters")
	}
	return trimmed, nil
}

func isHiddenNameRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// AcceptedSSHKeyTypes lists the key types a user may register.
func AcceptedSSHKeyTypes() []string {
	return slices.Clone(acceptedSSHKeyTypes)
}

// SSHPublicKeyAuthAlgorithms is the explicit signature-algorithm list for the
// server's PublicKeyAuthAlgorithms; SHA-1 ssh-rsa is never in it.
func SSHPublicKeyAuthAlgorithms() []string {
	return slices.Clone(sshPublicKeyAuthAlgorithms)
}

// SSHSignAlgorithmsFor names the signature algorithms a registered key type
// signs with at login. An unaccepted type has none.
func SSHSignAlgorithmsFor(keyType string) []string {
	switch {
	case keyType == ssh.KeyAlgoRSA:
		return []string{ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSASHA512}
	case slices.Contains(acceptedSSHKeyTypes, keyType):
		return []string{keyType}
	default:
		return nil
	}
}

// SSHKeyLimits are the per-user ceilings on registering keys.
type SSHKeyLimits struct {
	MaxActive   int
	AddsPerHour int
	MaxLifetime int
}

// DefaultSSHKeyLimits are 10 active keys, 5 adds an hour and 50 keys over the
// life of the account, revoked ones included.
func DefaultSSHKeyLimits() SSHKeyLimits {
	return SSHKeyLimits{MaxActive: 10, AddsPerHour: 5, MaxLifetime: 50}
}

// Check refuses another add once any ceiling is reached.
func (limits SSHKeyLimits) Check(active, addedLastHour, totalEver int) error {
	switch {
	case active >= limits.MaxActive:
		return fmt.Errorf(wrapReasonFormat, ErrSSHKeyLimit, "too many active keys")
	case addedLastHour >= limits.AddsPerHour:
		return fmt.Errorf(wrapReasonFormat, ErrSSHKeyLimit, "too many keys added this hour")
	case totalEver >= limits.MaxLifetime:
		return fmt.Errorf(wrapReasonFormat, ErrSSHKeyLimit, "too many keys over the life of the account")
	}
	return nil
}

// DefaultSSHKeyExpiry is one year from now.
func DefaultSSHKeyExpiry(now time.Time) time.Time {
	return now.AddDate(1, 0, 0)
}

// SSHKeyUsableAt says whether a key may authenticate: not revoked and not
// past its expiry.
func SSHKeyUsableAt(now time.Time, expiresAt, revokedAt *time.Time) bool {
	if revokedAt != nil {
		return false
	}
	return expiresAt == nil || now.Before(*expiresAt)
}
