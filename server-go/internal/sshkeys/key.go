// Package sshkeys keeps the public keys users register for the SSH bastion
// (EXC-966): which user holds which key, and when it stops working.
package sshkeys

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"
)

const idPrefix = "sshk_"

var idPattern = regexp.MustCompile(`^sshk_[0-9a-f]{32}$`)

var (
	// ErrNotFound is a key that does not exist, is not the caller's, or is already revoked.
	ErrNotFound = errors.New("ssh key not found")
	// ErrKeyInUse is a key already active for someone. The caller answers with
	// the same words as any other refused add, so it is no registration oracle.
	ErrKeyInUse = errors.New("ssh key is already registered")
)

// Key is one registered public key. No private material is ever received.
type Key struct {
	ID          string
	UserID      string
	Name        string
	Algorithm   string
	PublicKey   string
	Fingerprint string
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
	LastUsedAt  *time.Time
	LastUsedIP  string
}

// NewID is "sshk_" and 16 random bytes in hex.
func NewID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("make ssh key id: %w", err)
	}
	return idPrefix + hex.EncodeToString(raw), nil
}

// ValidID says whether id has the exact shape NewID makes.
func ValidID(id string) bool { return idPattern.MatchString(id) }
