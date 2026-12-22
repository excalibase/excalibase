// Package emailhash turns the address of a deleted account into a keyed digest (EXC-1111d), so the platform keeps
// recognising it (a second sign-up credit stays refused) without keeping it readable past 20 days.
package emailhash

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// MinKeyLen is the shortest ACCOUNT_EMAIL_HASH_KEY accepted (openssl rand -hex 32).
const MinKeyLen = 32

// Prefix marks a stored value as a digest, so a row is hashed once and a plain address is never read as one.
const Prefix = "ehash1:"

// domain keeps this key's digests apart from any other use of an HMAC over text.
const domain = "excalibase.deleted-account-email.v1\x00"

// ErrKeyMissing is a key that is absent or shorter than MinKeyLen. The message never holds the key.
var ErrKeyMissing = errors.New("ACCOUNT_EMAIL_HASH_KEY is missing or shorter than the minimum length")

// Hasher computes the digests under one key.
type Hasher struct{ key []byte }

// New returns a Hasher, or ErrKeyMissing for a key that is empty or too short.
func New(key string) (*Hasher, error) {
	key = strings.TrimSpace(key)
	if len(key) < MinKeyLen {
		return nil, fmt.Errorf("%w (need %d characters)", ErrKeyMissing, MinKeyLen)
	}
	return &Hasher{key: []byte(key)}, nil
}

// Hash is the digest of an address, lower-cased and trimmed first; a value that is already a digest comes back as it is.
func (h *Hasher) Hash(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	if IsHashed(address) {
		return address
	}
	mac := hmac.New(sha256.New, h.key)
	mac.Write([]byte(domain + address))
	return Prefix + hex.EncodeToString(mac.Sum(nil))
}

// IsHashed says whether a stored value is a digest made by Hash.
func IsHashed(value string) bool { return strings.HasPrefix(value, Prefix) }
