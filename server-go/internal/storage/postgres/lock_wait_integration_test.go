//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-914: two replicas are two stores, each with its own pools, on one
// platform database. The wait for a project's lock must cross between them.
func TestAcquireWaitCrossesBetweenTwoStoresOnOneDatabase(t *testing.T) {
	replicaA := testStore(t)
	replicaB, err := New(replicaA.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replicaB.Close() })
	key := storage.LockKey("function-secrets:", "proj-x")

	held, got, err := replicaA.LifecycleLock(key).Acquire(context.Background())
	if err != nil || !got {
		t.Fatalf("replica A: got=%v err=%v", got, err)
	}
	short, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := storage.AcquireWait(short, replicaB.LifecycleLock(key), 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("replica B took a key replica A holds: %v", err)
	}

	waited := make(chan error, 1)
	go func() {
		lease, err := storage.AcquireWait(context.Background(), replicaB.LifecycleLock(key), 20*time.Millisecond)
		if err == nil {
			err = lease.Release(context.Background())
		}
		waited <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := held.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replica B never took the key once replica A let go")
	}
	if inUse := replicaB.lockDB.Stats().InUse; inUse != 0 {
		t.Errorf("replica B's lock pool still holds %d connections", inUse)
	}
}
