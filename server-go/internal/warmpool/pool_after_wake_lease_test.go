package warmpool

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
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
