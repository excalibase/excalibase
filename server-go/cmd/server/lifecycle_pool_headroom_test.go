package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// boundedPool is a lock pool with as many connections as pgstore gives it: a
// held lock owns one, and a caller finding none free is told the pool is busy.
type boundedPool struct{ free int }

func (p *boundedPool) lock(int64) storage.LeaderLock { return boundedLock{p} }

type boundedLock struct{ pool *boundedPool }

func (l boundedLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	if l.pool.free == 0 {
		return nil, false, storage.ErrPoolBusy
	}
	l.pool.free--
	return &boundedLease{pool: l.pool}, true, nil
}

type boundedLease struct{ pool *boundedPool }

func (l *boundedLease) Release(context.Context) error { l.pool.free++; return nil }
func (*boundedLease) Valid(context.Context) bool      { return true }

func take(t *testing.T, pool *boundedPool, what string, mainPool int) {
	t.Helper()
	if _, got, err := pool.lock(0).Acquire(context.Background()); err != nil || !got {
		t.Fatalf("main pool %d: %s found its lock pool exhausted (%v)", mainPool, what, err)
	}
}

// EXC-914: at every pool size the control plane accepts, a full set of snapshot
// exports on the lifecycle pool, every other lifecycle connection held by an
// operation's lease, each of those operations taking an inner lock (secrets,
// budget or backup name), and one MySQL dump holding an inner lock for its whole
// run all get their locks. Nobody waits on a pool that the others have drained.
func TestEveryLockHolderGetsAConnectionAtFullLoad(t *testing.T) {
	for mainPool := config.MinPlatformDBMaxConns; mainPool <= 400; mainPool++ {
		lifecycle := &boundedPool{free: pgstore.LifecycleLockConns(mainPool)}
		inner := &boundedPool{free: pgstore.InnerLockConns(mainPool)}
		exports := snapshotExportCap(mainPool)
		for range exports {
			take(t, lifecycle, "a snapshot export", mainPool)
		}
		leases := lifecycle.free
		if leases < 2 {
			t.Fatalf("main pool %d: %d exports leave %d lifecycle connections for operations, want at least 2", mainPool, exports, leases)
		}
		for range leases {
			take(t, lifecycle, "an operation's lease", mainPool)
			take(t, inner, "an operation's inner lock", mainPool)
		}
		take(t, inner, "a MySQL dump's run lock", mainPool)
	}
}
