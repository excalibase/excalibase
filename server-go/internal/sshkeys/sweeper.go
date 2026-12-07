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
	tick     func(time.Duration) (<-chan time.Time, func())
}

func NewSweeper(store Store, interval time.Duration) *Sweeper {
	return &Sweeper{store: store, interval: interval, tick: func(d time.Duration) (<-chan time.Time, func()) {
		ticker := time.NewTicker(d)
		return ticker.C, ticker.Stop
	}}
}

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

func (s *Sweeper) sweep(ctx context.Context) {
	if _, err := s.store.PurgeChallenges(ctx, time.Now().UTC().Add(-challengeRetention)); err != nil {
		log.Printf("ERROR: purge old ssh key challenges: %v", err)
	}
	revoked, err := s.store.RevokeForDeletedUsers(ctx, time.Now().UTC())
	if err != nil {
		log.Printf("ERROR: revoke ssh keys of deleted users: %v", err)
		return
	}
	if revoked > 0 {
		log.Printf("ssh keys of deleted users revoked: %d", revoked)
	}
}
