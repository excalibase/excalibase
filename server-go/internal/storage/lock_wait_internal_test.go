package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

// stuckLease is a lease whose database has stopped answering: Release returns
// only when its context ends.
type stuckLease struct{ released chan error }

func (l stuckLease) Release(ctx context.Context) error {
	<-ctx.Done()
	l.released <- ctx.Err()
	return ctx.Err()
}
func (stuckLease) Valid(context.Context) bool { return true }

type stuckLock struct{ lease stuckLease }

func (l stuckLock) Acquire(context.Context) (LeaderLease, bool, error) { return l.lease, true, nil }

func TestHoldWaitReleaseHasADeadline(t *testing.T) {
	previous := releaseTimeout
	releaseTimeout = 30 * time.Millisecond
	t.Cleanup(func() { releaseTimeout = previous })
	lease := stuckLease{released: make(chan error, 1)}
	release, err := HoldWait(context.Background(), stuckLock{lease}, time.Second, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { release(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("releasing a lock on a database that does not answer never ended")
	}
	if err := <-lease.released; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("released with %v, want the deadline", err)
	}
}

func TestHoldWaitReleaseSurvivesACancelledCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	lease := stuckLease{released: make(chan error, 1)}
	previous := releaseTimeout
	releaseTimeout = 30 * time.Millisecond
	t.Cleanup(func() { releaseTimeout = previous })
	release, err := HoldWait(ctx, stuckLock{lease}, time.Second, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	start := time.Now()
	release()
	if err := <-lease.released; !errors.Is(err, context.DeadlineExceeded) || time.Since(start) < 20*time.Millisecond {
		t.Fatalf("a cancelled caller cut the release short: %v after %v", err, time.Since(start))
	}
}
