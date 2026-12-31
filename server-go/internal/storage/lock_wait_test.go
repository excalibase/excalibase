package storage_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

const pollEvery = 5 * time.Millisecond

func TestAcquireWaitTakesAFreeKeyAtOnce(t *testing.T) {
	source := locktest.NewSource()
	lease, err := storage.AcquireWait(context.Background(), source.Lock(7), pollEvery)
	if err != nil {
		t.Fatal(err)
	}
	if source.Holders() != 1 {
		t.Errorf("holders = %d, want 1", source.Holders())
	}
	_ = lease.Release(context.Background())
}

func TestAcquireWaitWaitsForAnotherHolderToLetGo(t *testing.T) {
	source := locktest.NewSource()
	first, _, _ := source.Lock(7).Acquire(context.Background())
	got := make(chan error, 1)
	go func() {
		lease, err := storage.AcquireWait(context.Background(), source.Lock(7), pollEvery)
		if err == nil {
			_ = lease.Release(context.Background())
		}
		got <- err
	}()
	select {
	case <-got:
		t.Fatal("a second caller took a key that is held")
	case <-time.After(10 * pollEvery):
	}
	_ = first.Release(context.Background())
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter never took the key once it was free")
	}
}

func TestAcquireWaitStopsWhenTheContextEnds(t *testing.T) {
	source := locktest.NewSource()
	_, _, _ = source.Lock(7).Acquire(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := storage.AcquireWait(ctx, source.Lock(7), pollEvery); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}

type failingLock struct{ err error }

func (l failingLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return nil, false, l.err
}

func TestAcquireWaitReturnsALockFailureWithoutRetrying(t *testing.T) {
	boom := errors.New("connection refused")
	if _, err := storage.AcquireWait(context.Background(), failingLock{boom}, pollEvery); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the lock's own", err)
	}
}

// cutLock is a lock whose question is still at the database when the wait ends:
// the driver then drops the connection and answers "bad connection".
type cutLock struct{}

func (cutLock) Acquire(ctx context.Context) (storage.LeaderLease, bool, error) {
	<-ctx.Done()
	return nil, false, fmt.Errorf("pg_try_advisory_lock: %w", driver.ErrBadConn)
}

// EXC-1511: a wait whose time runs out during the question is a wait that ran
// out, so the callers that answer "busy, retry" for it do not answer "unavailable".
func TestAcquireWaitAnswersTheDeadlineWhenItEndsDuringTheQuestion(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := storage.AcquireWait(ctx, cutLock{}, pollEvery); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	if _, err := storage.HoldWait(context.Background(), cutLock{}, 30*time.Millisecond, pollEvery); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("HoldWait err = %v, want the deadline", err)
	}
}

func TestAcquireWaitKeepsWaitingWhileThePoolIsBusy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := storage.AcquireWait(ctx, failingLock{storage.ErrPoolBusy}, pollEvery)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, a busy pool is waited out until the deadline", err)
	}
}

func TestLockKeyIsPositiveAndPerNameAndID(t *testing.T) {
	a, b := storage.LockKey("function-secrets:", "p1"), storage.LockKey("function-secrets:", "p2")
	if a <= 0 || b <= 0 || a == b {
		t.Fatalf("keys %d and %d must be positive and differ", a, b)
	}
	if a != storage.LockKey("function-secrets:", "p1") {
		t.Error("a key must be the same on every replica")
	}
	if a == storage.LockKey("host-mysql-run:", "p1") {
		t.Error("two uses of one project id must not share a key")
	}
}

func TestHoldWaitGivesTheKeyBackOnRelease(t *testing.T) {
	source := locktest.NewSource()
	release, err := storage.HoldWait(context.Background(), source.Lock(9), time.Second, pollEvery)
	if err != nil {
		t.Fatal(err)
	}
	if source.Holders() != 1 {
		t.Fatalf("holders = %d, want 1", source.Holders())
	}
	release()
	if source.Holders() != 0 {
		t.Fatalf("holders = %d after release", source.Holders())
	}
}

func TestHoldWaitGivesUpAtItsDeadline(t *testing.T) {
	source := locktest.NewSource()
	_, _, _ = source.Lock(9).Acquire(context.Background())
	if _, err := storage.HoldWait(context.Background(), source.Lock(9), 30*time.Millisecond, pollEvery); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
}
