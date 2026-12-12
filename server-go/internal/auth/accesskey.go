package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	// AccessKeyPrefix starts every access key ID and the bearer string built
	// from it: "EXCK<id>.<secret>" (EXC-763).
	AccessKeyPrefix = "EXCK"
	// accessKeyIDChars is the random part of the ID: 10 bytes, 16 base32 chars.
	accessKeyIDChars  = 16
	accessKeyIDBytes  = 10
	accessKeySepChar  = "."
	accessKeyHashSalt = "excalibase-access-key-v1\x00"
	// accessKeySecretBytes is the secret's entropy; accessKeySecretChars is its
	// length in unpadded base64url.
	accessKeySecretBytes = 32
	accessKeySecretChars = 43
	// AccessKeyHashAlg names how secret_hash was computed, stored beside it so a
	// stronger scheme can replace it row by row.
	AccessKeyHashAlg = "sha256-v1"
)

// idEncoding is base32 without padding: upper-case letters and 2-7, easy to
// read aloud and safe in a URL, a log line and a header.
var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// AccessKey is a freshly minted key. Raw is what the caller presents as a
// bearer token; it exists only in the response that creates the key.
type AccessKey struct {
	KeyID  string
	Secret string
	Raw    string
}

// GenerateAccessKey mints an ID and a secret from the system CSPRNG.
func GenerateAccessKey() (AccessKey, error) {
	id := make([]byte, accessKeyIDBytes)
	secret := make([]byte, accessKeySecretBytes)
	if _, err := rand.Read(id); err != nil {
		return AccessKey{}, fmt.Errorf("generate access key id: %w", err)
	}
	if _, err := rand.Read(secret); err != nil {
		return AccessKey{}, fmt.Errorf("generate access key secret: %w", err)
	}
	keyID := AccessKeyPrefix + idEncoding.EncodeToString(id)
	encoded := base64.RawURLEncoding.EncodeToString(secret)
	return AccessKey{KeyID: keyID, Secret: encoded, Raw: keyID + accessKeySepChar + encoded}, nil
}

// ParseAccessKey splits a bearer string into its ID and secret. It accepts
// only the exact shape GenerateAccessKey writes, so a legacy token or a
// truncated key never reaches a database lookup.
func ParseAccessKey(raw string) (keyID, secret string, ok bool) {
	keyID, secret, found := strings.Cut(raw, accessKeySepChar)
	if !found || !validKeyID(keyID) || !validSecret(secret) {
		return "", "", false
	}
	return keyID, secret, true
}

// IsAccessKeyShaped reports whether a bearer string claims to be an access
// key (by its prefix), well-formed or not.
func IsAccessKeyShaped(raw string) bool {
	return strings.HasPrefix(raw, AccessKeyPrefix)
}

func validKeyID(id string) bool {
	if len(id) != len(AccessKeyPrefix)+accessKeyIDChars || !strings.HasPrefix(id, AccessKeyPrefix) {
		return false
	}
	for _, c := range id[len(AccessKeyPrefix):] {
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

func validSecret(secret string) bool {
	if len(secret) != accessKeySecretChars {
		return false
	}
	for _, c := range secret {
		isAlnum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// HashAccessKeySecret returns the hex digest stored for a secret. The secret
// is 256 random bits, so a fast hash is enough: there is nothing to
// brute-force, and a deliberately slow hash on every API call would only be a
// CPU lever for an attacker. The fixed salt keeps it apart from HashToken.
func HashAccessKeySecret(secret string) string {
	sum := sha256.Sum256([]byte(accessKeyHashSalt + secret))
	return hex.EncodeToString(sum[:])
}

// VerifyAccessKeySecret compares a presented secret to the stored digest in
// constant time. An empty or malformed stored digest never matches.
func VerifyAccessKeySecret(secret, storedHash string) bool {
	presented := HashAccessKeySecret(secret)
	return subtle.ConstantTimeCompare([]byte(presented), []byte(storedHash)) == 1
}

// policyKeyHashPrefix marks the digest of a key that carries a policy. A binary that predates key policies compares
// the plain digest, so it refuses such a key instead of taking it for its owner's full credential.
const policyKeyHashPrefix = "policy-v1:"

// HashPolicyKeySecret is the stored digest of a key that carries a policy (EXC-981).
func HashPolicyKeySecret(secret string) string {
	return policyKeyHashPrefix + HashAccessKeySecret(secret)
}

// HashKeySecret is the digest stored for a key: the policy form when it carries a policy.
func HashKeySecret(secret string, withPolicy bool) string {
	if withPolicy {
		return HashPolicyKeySecret(secret)
	}
	return HashAccessKeySecret(secret)
}

// verifyKeySecret checks the secret against the digest form the key's own row calls for, so a row whose policy
// was cleared, or a digest of the other form, never verifies.
func verifyKeySecret(secret, storedHash string, withPolicy bool) bool {
	return subtle.ConstantTimeCompare([]byte(HashKeySecret(secret, withPolicy)), []byte(storedHash)) == 1
}
