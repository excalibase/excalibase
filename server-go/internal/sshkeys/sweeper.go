package sshkeys

import (
	"context"
	"log"
	"time"
)

// DefaultSweepInterval is how often keys of deleted accounts are revoked.
const DefaultSweepInterval = 10 * time.Minute

// Sweeper revokes the keys of accounts that were deleted. A key row has no
// foreign key to users on purpose, so audit rows survive the account; this is
// what stops such a key from authenticating. The statement is idempotent, so
// replicas need no leader.
type Sweeper struct {
	store    Store
	interval time.Duration
	expiry   ExpiryNotifier
	tick     func(time.Duration) (<-chan time.Time, func())
}

func NewSweeper(store Store, interval time.Duration) *Sweeper {
	return &Sweeper{store: store, interval: interval, tick: func(d time.Duration) (<-chan time.Time, func()) {
		ticker := time.NewTicker(d)
		return ticker.C, ticker.Stop
	}}
}

// ExpiryNotifier mails one expiry reminder.
type ExpiryNotifier interface {
	KeyExpiring(ctx context.Context, reminder ExpiryReminder)
}

// SetExpiryNotifier turns the expiry reminders on. Without one nothing is
// claimed, because a claimed reminder is never sent again.
func (s *Sweeper) SetExpiryNotifier(notifier ExpiryNotifier) { s.expiry = notifier }

// SendsExpiryReminders reports whether a notifier is set.
func (s *Sweeper) SendsExpiryReminders() bool { return s.expiry != nil }

// Run sweeps once at start, so a restart never leaves a deleted user's key
// active for a whole interval, then on every tick until ctx ends.
func (s *Sweeper) Run(ctx context.Context) {
	ticks, stop := s.tick(s.interval)
	defer stop()
	s.sweep(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			s.sweep(ctx)
		}
	}
}

// challengeRetention keeps a challenge for the hour its user's budget counts,
// and past its own life, before it is deleted.
const challengeRetention = 2 * time.Hour

// tombstoneRetention is how long a deleted account's revoked key rows stay before they are deleted.
// The row is what carries the revoke to the bastion's copy of the key list. The bastion pulls every
// SSH_BASTION_KEY_PULL_SECONDS (10 by default) and refuses every login once its last good pull is older
// than SSH_BASTION_KEY_MAX_STALE_SECONDS (120 by default); both may be set up to 86400 seconds. A bastion
// within that limit has therefore pulled any tombstone younger than a day; three days is that day, tripled,
// so a pull outage or a long weekend of retries still delivers the revoke before the row (and with it the
// key's name, public key and last address) is deleted.
const tombstoneRetention = 72 * time.Hour

func (s *Sweeper) sweep(ctx context.Context) {
	now := time.Now().UTC()
	s.purgeTombstones(ctx, now)
	if _, err := s.store.PurgeChallenges(ctx, now.Add(-challengeRetention)); err != nil {
		log.Printf("ERROR: purge old ssh key challenges: %v", err)
	}
	if _, err := s.store.PurgePending(ctx, now.Add(-challengeRetention)); err != nil {
		log.Printf("ERROR: purge old pending ssh keys: %v", err)
	}
	s.remind(ctx, now)
	revoked, err := s.store.RevokeForDeletedUsers(ctx, now)
	if err != nil {
		log.Printf("ERROR: revoke ssh keys of deleted users: %v", err)
		return
	}
	if revoked > 0 {
		log.Printf("ssh keys of deleted users revoked: %d", revoked)
	}
}

func (s *Sweeper) purgeTombstones(ctx context.Context, now time.Time) {
	purged, err := s.store.PurgeRevokedOfDeletedUsers(ctx, now.Add(-tombstoneRetention))
	if err != nil {
		log.Printf("ERROR: purge revoked ssh keys of deleted users: %v", err)
		return
	}
	if purged > 0 {
		log.Printf("revoked ssh keys of deleted users purged: %d", purged)
	}
}

func (s *Sweeper) remind(ctx context.Context, now time.Time) {
	if s.expiry == nil {
		return
	}
	reminders, err := s.store.ClaimExpiryReminders(ctx, now)
	if err != nil {
		log.Printf("ERROR: claim ssh key expiry reminders: %v", err)
		return
	}
	for _, reminder := range reminders {
		s.expiry.KeyExpiring(ctx, reminder)
	}
}
