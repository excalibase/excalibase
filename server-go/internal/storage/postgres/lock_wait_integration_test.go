//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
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

// EXC-1511: replica B's question is at the database when its wait ends (the
// answer is held back). B must not hold the key, and must say its time ran out.
func TestAcquireWaitEndsDuringTheQuestionAsADeadline(t *testing.T) {
	replicaA := testStore(t)
	proxy, viaProxy := startQuietProxy(t, replicaA.databaseURL)
	replicaB, err := New(viaProxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replicaB.Close() })
	key := storage.LockKey("function-secrets:", "proj-held")

	held, got, err := replicaA.LifecycleLock(key).Acquire(context.Background())
	if err != nil || !got {
		t.Fatalf("replica A: got=%v err=%v", got, err)
	}
	// B opens its lock connection first, so the next question goes out at once.
	if _, got, err := replicaB.LifecycleLock(key).Acquire(context.Background()); err != nil || got {
		t.Fatalf("replica B before the hold: got=%v err=%v", got, err)
	}
	proxy.set(true, -1)
	short, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	lease, err := storage.AcquireWait(short, replicaB.LifecycleLock(key), 20*time.Millisecond)
	if lease != nil {
		t.Fatal("replica B took a key replica A holds")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the deadline", err)
	}
	if err := held.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// EXC-1511: the real secrets change on two replicas. Replica B's question
// reaches the database and its result is lost until the wait ends: B hears
// "busy", and a key the database had already given to B is free again.
func TestSecretsChangeOnPostgresIsBusyWhenTheAnswerIsLost(t *testing.T) {
	for name, heldByA := range map[string]bool{"another replica holds the key": true, "the key is free": false} {
		t.Run(name, func(t *testing.T) { secretsChangeWithALostAnswer(t, heldByA) })
	}
}

func secretsChangeWithALostAnswer(t *testing.T, heldByA bool) {
	ctx := context.Background()
	replicaA := testStore(t)
	proxy, viaProxy := startQuietProxy(t, replicaA.databaseURL)
	replicaB, err := New(viaProxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { replicaB.Close() })
	key := storage.LockKey("function-secrets:", "proj-cust")
	release := func() {}
	if heldByA {
		release, err = storage.HoldWait(ctx, replicaA.InnerLock(key), time.Second, 20*time.Millisecond)
		if err != nil {
			t.Fatalf("replica A: %v", err)
		}
	}
	// B opens its lock connection first, so the next question goes out at once.
	warm, got, err := replicaB.InnerLock(storage.LockKey("function-secrets:", "proj-other")).Acquire(ctx)
	if err != nil || !got {
		t.Fatalf("replica B warm-up: got=%v err=%v", got, err)
	}
	if err := warm.Release(ctx); err != nil {
		t.Fatal(err)
	}
	edgefn.ShareSecretsLock(replicaB.InnerLock)
	t.Cleanup(func() { edgefn.ShareSecretsLock(nil) })

	proxy.set(false, lockQuestionPrepared+1)
	// With A holding the key, B's wait runs out. With the key free, the caller
	// ends the request once the database shows B has it.
	limit := 2 * time.Second
	if !heldByA {
		limit = 30 * time.Second
	}
	short, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		unlock, err := edgefn.LockProjectSecrets(short, "proj-cust")
		if unlock != nil {
			unlock()
		}
		answered <- err
	}()
	if !heldByA {
		awaitAdvisoryLock(short, t, replicaA, key)
		cancel()
	}
	if err := <-answered; !errors.Is(err, edgefn.ErrSecretsBusy) {
		t.Fatalf("err = %v, want ErrSecretsBusy", err)
	}
	release()
	free, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	lease, err := storage.AcquireWait(free, replicaA.InnerLock(key), 20*time.Millisecond)
	if err != nil {
		t.Fatalf("the key is still taken after B gave up: %v", err)
	}
	if err := lease.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

// lockQuestionPrepared is the size of the server's answer to the first of the
// driver's two round trips for the lock question (parse done, parameter, row,
// ready). One byte more lets the question run, and only its result is lost.
const lockQuestionPrepared = 5 + 11 + 46 + 6

// awaitAdvisoryLock returns once the database shows key as held.
func awaitAdvisoryLock(ctx context.Context, t *testing.T, s *Store, key int64) {
	t.Helper()
	const held = `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory'
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND (classid::bigint << 32 | objid::bigint) = $1)`
	for found := false; !found; {
		if err := s.db.QueryRowContext(ctx, held, key).Scan(&found); err != nil {
			t.Fatalf("the database never gave replica B the key: %v", err)
		}
	}
}
