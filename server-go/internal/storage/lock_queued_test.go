package storage_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

type brokenLock struct {
	err   error
	asked int
}

func (b *brokenLock) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	b.asked++
	return nil, false, b.err
}

// Only a full pool is waited for: a database that answers with an error is told at once.
func TestAcquireQueuedDoesNotWaitOnADatabaseError(t *testing.T) {
	broken := errors.New("connection refused")
	lock := &brokenLock{err: broken}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, got, err := storage.AcquireQueued(ctx, lock); got || !errors.Is(err, broken) || lock.asked != 1 {
		t.Errorf("got=%v err=%v asked %d times", got, err, lock.asked)
	}
}

// Where nobody can leave, the wait for a full pool still ends.
func TestAcquireQueuedEndsWhereNobodyCanLeave(t *testing.T) {
	was := storage.PoolWait
	storage.PoolWait = 300 * time.Millisecond
	defer func() { storage.PoolWait = was }()
	lock := &brokenLock{err: storage.ErrPoolBusy}
	start := time.Now()
	_, got, err := storage.AcquireQueued(context.Background(), lock)
	if got || !errors.Is(err, storage.ErrPoolBusy) || time.Since(start) > 3*time.Second || lock.asked < 2 {
		t.Errorf("got=%v err=%v after %s, asked %d times", got, err, time.Since(start), lock.asked)
	}
}
