package sshkeys

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An account with no password cannot be asked for one before a key is added.
// It proves it holds the key the same way, and the key then waits outside the
// keys table until the link mailed to the account is used.

// ErrNoPending is a link that was never issued to this user or is already spent.
var ErrNoPending = errors.New("no such pending ssh key")

// ErrUnknownLink is a refused confirm whose token matched no link of the
// caller's. It is ErrCannotAdd to the caller, with the same text; it only lets
// a handler keep guessed tokens out of the audit log.
var ErrUnknownLink = fmt.Errorf("%w", ErrCannotAdd)

const confirmTokenBytes = 32

// PendingRecord is a proven key waiting for its link, kept under a hash of the link's token.
type PendingRecord struct {
	Hash      string
	Key       Key
	CreatedAt time.Time
	ConfirmBy time.Time
}

// ExpiryReminder is one mail that is due: the key, its owner's address and
// which notice it is (14 or 3 days).
type ExpiryReminder struct {
	Email    string
	DaysLeft int
	Key      Key
}

// AddPending checks the proof exactly as Add does, then holds the key and
// returns the token that activates it. The token goes into a mail, never into
// an answer to the caller.
func (s *Service) AddPending(ctx context.Context, req AddRequest) (*Key, string, error) {
	now := s.now().UTC()
	key, err := s.provenKeyFor(ctx, req, now)
	if err != nil {
		return nil, "", err
	}
	raw := make([]byte, confirmTokenBytes)
	if _, err := s.random(raw); err != nil {
		return nil, "", fmt.Errorf("make ssh key confirmation token: %w", err)
	}
	token := hex.EncodeToString(raw)
	record := PendingRecord{Hash: challengeHash(token), Key: *key, CreatedAt: now, ConfirmBy: now.Add(domain.SSHKeyConfirmTTL)}
	if err := s.store.StorePending(ctx, record); err != nil {
		return nil, "", err
	}
	return key, token, nil
}

// Confirm activates the key behind the user's own link, once. Every refusal
// is the same error as a refused add.
func (s *Service) Confirm(ctx context.Context, userID, token string) (*Key, error) {
	now := s.now().UTC()
	record, err := s.store.BurnPending(ctx, userID, challengeHash(token), now)
	if errors.Is(err, ErrNoPending) {
		return nil, ErrUnknownLink
	}
	if err != nil {
		return nil, err
	}
	if !now.Before(record.ConfirmBy) {
		return nil, ErrCannotAdd
	}
	key := record.Key
	key.CreatedAt = now
	return s.create(ctx, &key, now)
}
