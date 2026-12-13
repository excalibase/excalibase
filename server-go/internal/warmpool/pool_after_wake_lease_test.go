package warmpool

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// renewCounting counts renewals, and fails them from failFrom on (0 = never).
type renewCounting struct {
	fakeLeases
	renews   atomic.Int32
	failFrom int32
}

func (l *renewCounting) Renew(context.Context, Lease) error {
	n := l.renews.Add(1)
	if l.failFrom > 0 && n >= l.failFrom {
		return errors.New("lease taken by another holder")
	}
	return nil
}

// A watcher restart can take as long as the project stays busy, longer than the
// lease's TTL: the lease is renewed for as long as it runs (review of PR 1008).
func TestWakeRenewsTheLeaseWhileTheWatchersRestart(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	leases := &renewCounting{}
	w.pool.cfg.Leases = leases
	w.pool.cfg.AfterWake = func(ctx context.Context, _ Database) error {
		before := leases.renews.Load()
		deadline := time.Now().Add(2 * time.Second)
		for leases.renews.Load() < before+2 {
			if time.Now().After(deadline) {
				return errors.New("the lease was not renewed while the restart ran")
			}
			time.Sleep(time.Millisecond)
		}
		return nil
	}
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
}

// A lease that cannot be renewed stops the restart: someone else may hold the disk.
func TestWakeStopsTheWatcherRestartWhenTheLeaseIsLost(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	leases := &renewCounting{failFrom: 1}
	w.pool.cfg.Leases = leases
	stopped := false
	w.pool.cfg.AfterWake = func(ctx context.Context, _ Database) error {
		select {
		case <-ctx.Done():
			stopped = true
			return ctx.Err()
		case <-time.After(2 * time.Second):
			return nil
		}
	}
	err := w.pool.Wake(context.Background(), testDatabase())
	if !stopped || err == nil {
		t.Fatalf("restart stopped=%v err=%v", stopped, err)
	}
}

// blockingRenew holds a renewal in flight until its context ends, like a database
// round trip, and fails with that context's error.
type blockingRenew struct {
	fakeLeases
	started chan struct{}
	once    atomic.Bool
}

func (l *blockingRenew) Renew(ctx context.Context, _ Lease) error {
	if l.once.CompareAndSwap(false, true) {
		close(l.started)
	}
	<-ctx.Done()
	return ctx.Err()
}

// A restart that worked is not a lost lease: a renewal still in flight when the
// restart ends fails with "context canceled", and that is not reported
// (review of PR 1008, second round).
func TestWakeDoesNotReportALostLeaseWhenTheRestartWorked(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	leases := &blockingRenew{started: make(chan struct{})}
	w.pool.cfg.Leases = leases
	w.pool.cfg.AfterWake = func(ctx context.Context, _ Database) error {
		select {
		case <-leases.started:
			return nil
		case <-time.After(2 * time.Second):
			return errors.New("no renewal was in flight")
		}
	}
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatalf("a restart that worked was reported as failed: %v", err)
	}
}

// failingAfterCancel is a renewal that fails for a real reason (another replica
// took the lease), reported only once the restart has already ended.
type failingAfterCancel struct {
	blockingRenew
}

func (l *failingAfterCancel) Renew(ctx context.Context, _ Lease) error {
	if l.once.CompareAndSwap(false, true) {
		close(l.started)
	}
	<-ctx.Done()
	return storage.ErrWarmDiskLeaseLost
}

// A real renewal failure that lands after the restart ended is still reported;
// only a cancellation caused by the restart ending is dropped (review of PR 1008,
// third round).
func TestWakeReportsARealLeaseLossThatLandsAfterTheRestartEnded(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	leases := &failingAfterCancel{blockingRenew{started: make(chan struct{})}}
	w.pool.cfg.Leases = leases
	w.pool.cfg.AfterWake = func(ctx context.Context, _ Database) error {
		select {
		case <-leases.started:
			return nil
		case <-time.After(2 * time.Second):
			return errors.New("no renewal was in flight")
		}
	}
	err := w.pool.Wake(context.Background(), testDatabase())
	if !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a real lease loss was dropped: %v", err)
	}
}
