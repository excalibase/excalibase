package warmpool

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// The wake answers once Postgres serves; the watcher restart (a Helm install
// that waits for the watcher pod) runs after it, under the same disk lease.
func TestWakeAnswersBeforeTheWatchersRestart(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	started, finish := make(chan struct{}), make(chan struct{})
	w.pool.cfg.AfterWake = func(context.Context, Database) error {
		close(started)
		<-finish
		return nil
	}
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the watcher restart never started")
	}
	if w.leases.released != 0 {
		t.Fatal("the lease was given back while the watchers restart")
	}
	close(finish)
	w.pool.WaitWatchers()
	if w.leases.released != 1 {
		t.Fatalf("released %d leases after the restart", w.leases.released)
	}
}

// A restart that fails is still reported as ErrWatchersStopped, to the pool's
// owner, since the wake already answered.
func TestWakeReportsAFailedBackgroundRestart(t *testing.T) {
	w := newPoolWorld(t, warmSteps())
	cause := errors.New("project busy")
	w.pool.cfg.AfterWake = func(context.Context, Database) error { return cause }
	var mu sync.Mutex
	var got error
	w.pool.cfg.WatchersStopped = func(_ Database, err error) {
		mu.Lock()
		defer mu.Unlock()
		got = err
	}
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatalf("a failed restart failed the wake: %v", err)
	}
	w.pool.WaitWatchers()
	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(got, ErrWatchersStopped) || !errors.Is(got, cause) {
		t.Fatalf("got %v", got)
	}
}

// A wake that fails starts no restart and gives the lease back at once.
func TestAFailedWakeStartsNoRestart(t *testing.T) {
	steps := warmSteps()
	w := newPoolWorld(t, steps)
	steps.failFence = errors.New("fence refused")
	if err := w.pool.Wake(context.Background(), testDatabase()); err == nil {
		t.Fatal("the wake of a database that never serves succeeded")
	}
	w.pool.WaitWatchers()
	if len(w.woken) != 0 || w.leases.released != 1 {
		t.Fatalf("restarts %v, released %d", w.woken, w.leases.released)
	}
}

// wakeAndWait wakes the database, waits for the background restart, and returns
// what the restart reported.
func wakeAndWait(t *testing.T, w *poolWorld) error {
	t.Helper()
	var mu sync.Mutex
	var reported error
	w.pool.cfg.WatchersStopped = func(_ Database, err error) {
		mu.Lock()
		defer mu.Unlock()
		reported = err
	}
	if err := w.pool.Wake(context.Background(), testDatabase()); err != nil {
		t.Fatalf("the wake failed: %v", err)
	}
	w.pool.WaitWatchers()
	mu.Lock()
	defer mu.Unlock()
	return reported
}
