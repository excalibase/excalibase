//go:build integration

package service

import (
	"context"
	"testing"
	"time"
)

// EXC-1395 on a real platform database: a switchover ends the session that holds a run's lease. The run is told
// no, also while another copy of the platform, or the same one, holds the project again.
func TestARunIsToldItsLeaseIsGoneOnARealPlatformDatabase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	platform := startPlatformPostgres(t)
	running, other := NewAdvisoryOperationClaimer(platform.LifecycleLock), NewAdvisoryOperationClaimer(platform.LifecycleLock)
	for name, next := range map[string]ProjectOperationClaimer{"the other copy": other, "the same process": running} {
		first, release, got := claimAsARun(t, ctx, running)
		if !got || !ownLeaseAlive(first) {
			t.Fatalf("%s: claimed %v, alive %v", name, got, ownLeaseAlive(first))
		}
		if _, _, taken := claimAsARun(t, ctx, other); taken {
			t.Fatalf("%s: a held project was taken", name)
		}
		if _, err := platform.DB().ExecContext(ctx, `SELECT pg_terminate_backend(pid, 10000) FROM pg_locks
			WHERE locktype = 'advisory' AND pid <> pg_backend_pid()`); err != nil {
			t.Fatalf("end the holder's session: %v", err)
		}
		second, again, got := claimAsARun(t, ctx, next)
		if !got {
			t.Fatalf("%s: the dropped lease was not free", name)
		}
		if ownLeaseAlive(first) || !ownLeaseAlive(second) {
			t.Fatalf("%s: dropped run alive %v, the new one %v", name, ownLeaseAlive(first), ownLeaseAlive(second))
		}
		release()
		if !ownLeaseAlive(second) {
			t.Fatalf("%s: the dropped run's release ended the new lease", name)
		}
		again()
	}
}

func claimAsARun(t *testing.T, ctx context.Context, claimer ProjectOperationClaimer) (context.Context, func(), bool) {
	t.Helper()
	run := watchLease(ctx)
	release, got, err := claimer.Claim(run, "proj-switched", OperationRestore)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return run, release, got
}
