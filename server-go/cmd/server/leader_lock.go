package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// leaderLock is the one leadership claim every background loop uses, in every
// deployment mode: a Postgres advisory lock, so that however many replicas run
// (a rolling update overlaps two even on one host) at most one runs the loop.
// The Postgres store shares one database session across all claims; without
// that each claim pinned its own pool connection, and the schedulers alone
// outnumbered the pool (EXC-746). The session must not sit behind a
// transaction-mode pooler, which would silently drop the lock.
//
// No store means no leader: a loop that cannot prove it leads does not run.
func leaderLock(sqlStore storage.PlatformStore, key int64) storage.LeaderLock {
	if sqlStore == nil {
		return noLeader{}
	}
	if shared, ok := sqlStore.(interface {
		LeaderLock(key int64) storage.LeaderLock
	}); ok {
		return shared.LeaderLock(key)
	}
	return pgstore.NewAdvisoryLock(sqlStore.DB(), key)
}

type noLeader struct{}

func (noLeader) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return nil, false, nil
}
