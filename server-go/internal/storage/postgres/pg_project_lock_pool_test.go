//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Many confirms for different projects hold their locks at once through a
// slow copy. They may take only a bounded share of the lock pool and none of
// the main pool, so the platform keeps answering other requests.
func TestLockProject_ManySlowHoldersLeaveBothPoolsUsable(t *testing.T) {
	store := testStore(t)
	store.DB().SetMaxOpenConns(3)
	innerMax := store.innerLockDB.Stats().MaxOpenConnections

	_, refused, releases := lockManyProjects(store, 24)
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	if granted := len(releases); granted == 0 || granted > max(1, innerMax/2) {
		t.Fatalf("granted %d locks, want between 1 and %d", granted, max(1, innerMax/2))
	}
	for _, err := range refused {
		if !errors.Is(err, storage.ErrPoolBusy) {
			t.Fatalf("a refused lock must be the retryable busy error, got %v", err)
		}
	}
	if used := store.DB().Stats().InUse; used != 0 {
		t.Fatalf("project locks hold %d main-pool connections, want 0", used)
	}
	if free := innerMax - store.innerLockDB.Stats().InUse; free < innerMax/2 {
		t.Fatalf("project locks left %d of %d lock-pool connections free", free, innerMax)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for i := 0; i < 3; i++ {
		if err := store.DB().PingContext(ctx); err != nil {
			t.Fatalf("main pool unusable while confirms hold locks: %v", err)
		}
	}
}

// lockManyProjects asks for callers locks on different projects at once and
// returns how many were granted, the refusals and the releases of the granted.
func lockManyProjects(store *Store, callers int) (int, []error, []func()) {
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		refused  []error
		releases []func()
	)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			release, err := store.LockProject(context.Background(), fmt.Sprintf("confirm:slow-%d", i))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				refused = append(refused, err)
				return
			}
			releases = append(releases, release)
		}(i)
	}
	wg.Wait()
	return len(releases), refused, releases
}

// A refused or cancelled lock gives back its slot and its connection.
func TestLockProject_CancelledWaiterFreesItsSlot(t *testing.T) {
	store := testStore(t)
	held, err := store.LockProject(context.Background(), "confirm:cancel-a")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := store.LockProject(ctx, "confirm:cancel-a"); err == nil {
		t.Fatal("a waiter whose context ended must not get the lock")
	}
	held()
	deadline := time.Now().Add(5 * time.Second)
	for store.innerLockDB.Stats().InUse != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if used := store.innerLockDB.Stats().InUse; used != 0 {
		t.Fatalf("%d lock-pool connections still held", used)
	}
	again, err := store.LockProject(context.Background(), "confirm:cancel-a")
	if err != nil {
		t.Fatalf("the key must be free after the waiter left: %v", err)
	}
	again()
}

// A confirm that holds a project's lock through a long copy must not make a
// waiter for the same key fail with the busy error: it waits for the lock as
// long as its own context allows, holding no slot or connection meanwhile.
func TestLockProject_WaiterOutlastsTheBusyBoundWhileAnotherHoldsTheLock(t *testing.T) {
	store := testStore(t)
	held, err := store.LockProject(context.Background(), "confirm:long-copy")
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		release func()
		err     error
	}
	got := make(chan result, 1)
	go func() {
		release, err := store.LockProject(context.Background(), "confirm:long-copy")
		got <- result{release, err}
	}()
	time.Sleep(projectLockWait + time.Second)
	// The waiter takes a connection for an instant on each try, so one reading can land inside a try.
	lowest := store.innerLockDB.Stats().InUse
	for range 10 {
		time.Sleep(20 * time.Millisecond)
		lowest = min(lowest, store.innerLockDB.Stats().InUse)
	}
	if lowest > 1 {
		t.Fatalf("a waiting caller holds %d lock-pool connections, want only the holder's", lowest)
	}
	held()
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("a waiter must get the lock once it is released, got %v", r.err)
		}
		r.release()
	case <-time.After(5 * time.Second):
		t.Fatal("the waiter did not get the lock after the release")
	}
}
