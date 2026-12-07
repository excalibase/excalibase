package sshkeys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var (
	// ErrCannotAdd is every refusal about the key, the proof or the challenge.
	// It is one error with one text, so adding is no oracle for whether a key
	// is registered or by whom.
	ErrCannotAdd = errors.New("cannot add this key")
	// ErrNoChallenge is a challenge that was never issued to this user or is already spent.
	ErrNoChallenge = errors.New("no such ssh key challenge")
)

// Challenge is what the user signs with `ssh-keygen -Y sign`.
type Challenge struct {
	Text        string
	Fingerprint string
	ExpiresAt   time.Time
}

// ChallengeRecord is what is kept of a challenge: a hash, never the text.
type ChallengeRecord struct {
	Hash        string
	UserID      string
	Fingerprint string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// AddRequest is a key with the signed challenge that proves the caller holds it.
type AddRequest struct {
	UserID    string
	PublicKey string
	Name      string
	Challenge string
	Signature string
	// ExpiresAt overrides the one-year default; NoExpiry asks for none.
	ExpiresAt *time.Time
	NoExpiry  bool
}

func challengeHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// NewChallenge issues a challenge for any key that could be registered. It
// does not look at whether the key already is: that would say so.
func (s *Service) NewChallenge(ctx context.Context, userID, publicKey string) (*Challenge, error) {
	parsed, err := domain.ParseSSHPublicKey(publicKey)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, domain.SSHKeyChallengeNonceBytes)
	if _, err := s.random(nonce); err != nil {
		return nil, fmt.Errorf("make ssh key challenge: %w", err)
	}
	now := s.now().UTC()
	expires := now.Add(domain.SSHKeyChallengeTTL)
	text, err := domain.NewSSHKeyChallenge(nonce, userID, parsed.Fingerprint, expires)
	if err != nil {
		return nil, err
	}
	record := ChallengeRecord{Hash: challengeHash(text), UserID: userID, Fingerprint: parsed.Fingerprint, CreatedAt: now, ExpiresAt: expires}
	if err := s.store.IssueChallenge(ctx, record); err != nil {
		return nil, err
	}
	return &Challenge{Text: text, Fingerprint: parsed.Fingerprint, ExpiresAt: expires}, nil
}

// CheckAdd says what is wrong with the name or the expiry, and nothing about
// the key. A handler calls it before asking for the password and a code, so a
// typo spends neither a one-time code nor the challenge.
func (s *Service) CheckAdd(req AddRequest) error {
	_, _, err := checkedNameAndExpiry(req, s.now().UTC())
	return err
}

func checkedNameAndExpiry(req AddRequest, now time.Time) (string, *time.Time, error) {
	name, err := domain.ValidateSSHKeyName(req.Name)
	if err != nil {
		return "", nil, err
	}
	expires, err := keyExpiry(req, now)
	return name, expires, err
}

// Add registers a key once the caller has signed their challenge for it. The
// challenge is spent before anything about the key or the proof is checked,
// so each one buys a single attempt.
func (s *Service) Add(ctx context.Context, req AddRequest) (*Key, error) {
	now := s.now().UTC()
	key, err := s.provenKeyFor(ctx, req, now)
	if err != nil {
		return nil, err
	}
	return s.create(ctx, key, now)
}

// provenKeyFor spends the challenge and returns the key it proved, not yet stored.
func (s *Service) provenKeyFor(ctx context.Context, req AddRequest, now time.Time) (*Key, error) {
	name, expires, err := checkedNameAndExpiry(req, now)
	if err != nil {
		return nil, err
	}
	record, err := s.store.BurnChallenge(ctx, req.UserID, challengeHash(req.Challenge), now)
	if errors.Is(err, ErrNoChallenge) {
		return nil, ErrCannotAdd
	}
	if err != nil {
		return nil, err
	}
	parsed, ok := provenKey(req, record, now)
	if !ok {
		return nil, ErrCannotAdd
	}
	id, err := NewID()
	if err != nil {
		return nil, err
	}
	return &Key{ID: id, UserID: req.UserID, Name: name, Algorithm: parsed.Algorithm, PublicKey: parsed.PublicKey,
		Fingerprint: parsed.Fingerprint, CreatedAt: now, ExpiresAt: expires}, nil
}

func (s *Service) create(ctx context.Context, key *Key, now time.Time) (*Key, error) {
	if err := s.store.Create(ctx, key, now); err != nil {
		if errors.Is(err, ErrKeyInUse) {
			return nil, ErrCannotAdd
		}
		return nil, err
	}
	return key, nil
}

// provenKey is the submitted key when the spent challenge is still alive, was
// issued for that key, and carries the key's own signature.
func provenKey(req AddRequest, record *ChallengeRecord, now time.Time) (domain.ParsedSSHKey, bool) {
	if !now.Before(record.ExpiresAt) {
		return domain.ParsedSSHKey{}, false
	}
	parsed, err := domain.ParseSSHPublicKey(req.PublicKey)
	if err != nil || parsed.Fingerprint != record.Fingerprint {
		return domain.ParsedSSHKey{}, false
	}
	if domain.VerifySSHKeyOwnership(req.Signature, []byte(req.Challenge), parsed.Key) != nil {
		return domain.ParsedSSHKey{}, false
	}
	return parsed, true
}

func keyExpiry(req AddRequest, now time.Time) (*time.Time, error) {
	switch {
	case req.NoExpiry && req.ExpiresAt != nil:
		return nil, fmt.Errorf("%w: choose an expiry or none, not both", domain.ErrInvalidSSHKey)
	case req.NoExpiry:
		return nil, nil
	case req.ExpiresAt == nil:
		expires := domain.DefaultSSHKeyExpiry(now)
		return &expires, nil
	case !req.ExpiresAt.After(now):
		return nil, fmt.Errorf("%w: the expiry must be in the future", domain.ErrInvalidSSHKey)
	}
	expires := req.ExpiresAt.UTC()
	return &expires, nil
}
