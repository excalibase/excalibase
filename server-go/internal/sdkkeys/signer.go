// Package sdkkeys manages a project's SDK api keys through excalibase-auth,
// which alone mints and stores them. The control plane authenticates to auth
// with a short key-admin token signed by the platform key it already holds;
// the browser never sees that credential.
package sdkkeys

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

const (
	// These must match excalibase-auth: its key routes accept exactly this
	// use and audience, and the engine's "excalibase:" audience check and
	// access-only token_use check both refuse it.
	tokenUseKeyAdmin       = "key_admin"
	tokenUseUserAdmin      = "user_admin"
	keyAdminAudiencePrefix = "excalibase-auth:"
	keyAdminIssuer         = "excalibase"
	keyAdminSubject        = "svc-provisioning"
	keyAdminLifetime       = 60 * time.Second
)

type secretReader interface {
	Get(path string) (map[string]string, error)
}

// Signer mints key-admin and user-admin tokens with the platform signing key.
type Signer struct {
	vault secretReader
	now   func() time.Time
}

func NewSigner(vault secretReader) *Signer {
	return &Signer{vault: vault, now: time.Now}
}

// Sign returns a token that lets its bearer manage projectID's api keys at
// the auth service for one minute.
func (s *Signer) Sign(projectID, orgSlug string) (string, error) {
	return s.mint(projectID, orgSlug, tokenUseKeyAdmin, nil)
}

// SignUserAdmin returns a one-minute token that lets its bearer list
// projectID's end users and set their roles at the auth service. actor is the
// platform user on whose behalf the call is made; auth refuses a token
// without one, and so does this signer.
func (s *Signer) SignUserAdmin(projectID, orgSlug, actor string) (string, error) {
	if actor == "" {
		return "", errors.New("a user-admin token must name its actor")
	}
	return s.mint(projectID, orgSlug, tokenUseUserAdmin, jwt.MapClaims{"actor": actor})
}

func (s *Signer) mint(projectID, orgSlug, use string, extra jwt.MapClaims) (string, error) {
	key, kid, err := s.signingKey()
	if err != nil {
		return "", err
	}
	jti := make([]byte, 16)
	if _, err := rand.Read(jti); err != nil {
		return "", fmt.Errorf("token id: %w", err)
	}
	now := s.now()
	claims := jwt.MapClaims{
		"iss":       keyAdminIssuer,
		"sub":       keyAdminSubject,
		"aud":       []string{keyAdminAudiencePrefix + projectID},
		"projectId": projectID,
		"orgSlug":   orgSlug,
		"token_use": use,
		"jti":       hex.EncodeToString(jti),
		"iat":       now.Unix(),
		"exp":       now.Add(keyAdminLifetime).Unix(),
	}
	for name, value := range extra {
		claims[name] = value
	}
	token := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	token.Header["kid"] = kid
	return token.SignedString(key)
}

// signingKey is the key that signs now, with the kid its public half publishes under.
func (s *Signer) signingKey() (*ecdsa.PrivateKey, string, error) {
	current, err := vault.LoadCurrentKey(s.vault)
	if err != nil {
		return nil, "", fmt.Errorf("read platform signing key: %w", err)
	}
	block, _ := pem.Decode([]byte(current.PrivatePEM))
	if block == nil {
		return nil, "", errors.New("platform signing key is not PEM")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, "", fmt.Errorf("parse platform signing key: %w", err)
	}
	return key, current.KID, nil
}
