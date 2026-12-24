package sshkeys

import (
	"context"
	"crypto/rand"
	"time"
)

// Store keeps key rows. Every read and write that names a user is scoped to
// that user inside the statement, so a key id alone reaches nothing.
type Store interface {
	// Create inserts an active key, refusing it past the per-user limits
	// (domain.ErrSSHKeyLimit) or when its fingerprint is active for anyone (ErrKeyInUse).
	Create(ctx context.Context, key *Key, now time.Time) error
	// ListByUser returns the user's keys that are not revoked, oldest first.
	ListByUser(ctx context.Context, userID string) ([]*Key, error)
	// Revoke soft-deletes the user's own active key; ErrNotFound otherwise.
	Revoke(ctx context.Context, userID, id string, now time.Time) (*Key, error)
	// RevokeForDeletedUsers revokes every active key whose user no longer exists.
	RevokeForDeletedUsers(ctx context.Context, now time.Time) (int64, error)
	// PurgeRevokedOfDeletedUsers deletes the revoked rows of deleted users revoked before the given time.
	PurgeRevokedOfDeletedUsers(ctx context.Context, before time.Time) (int64, error)
	// IssueChallenge stores a challenge, refusing it past the user's adds-per-hour budget (domain.ErrSSHKeyLimit).
	IssueChallenge(ctx context.Context, record ChallengeRecord) error
	// BurnChallenge spends the user's own unspent challenge, exactly once; ErrNoChallenge otherwise.
	BurnChallenge(ctx context.Context, userID, hash string, now time.Time) (*ChallengeRecord, error)
	// PurgeChallenges deletes challenges created before the given time.
	PurgeChallenges(ctx context.Context, before time.Time) (int64, error)
	// StorePending holds a proven key until its mailed link is used.
	StorePending(ctx context.Context, record PendingRecord) error
	// ConfirmPending spends the user's own unspent link and saves its key, both or neither;
	// ErrNoPending for a link that is not there, ErrCannotAdd for one past its time.
	ConfirmPending(ctx context.Context, userID, hash string, now time.Time) (*Key, error)
	// PurgePending deletes pending keys created before the given time.
	PurgePending(ctx context.Context, before time.Time) (int64, error)
	// ClaimExpiryReminders returns the reminders that are due and marks them sent, each once.
	ClaimExpiryReminders(ctx context.Context, now time.Time) ([]ExpiryReminder, error)
}

// Service is what handlers call.
type Service struct {
	store  Store
	now    func() time.Time
	random func([]byte) (int, error)
}

func NewService(store Store) *Service {
	return &Service{store: store, now: time.Now, random: rand.Read}
}

// List returns the user's keys; never nil.
func (s *Service) List(ctx context.Context, userID string) ([]*Key, error) {
	keys, err := s.store.ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if keys == nil {
		keys = []*Key{}
	}
	return keys, nil
}

// Revoke ends the user's own key.
func (s *Service) Revoke(ctx context.Context, userID, id string) (*Key, error) {
	return s.store.Revoke(ctx, userID, id, s.now().UTC())
}
