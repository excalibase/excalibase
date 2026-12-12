//go:build integration

package postgres

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

const warmDisk = "proj-a/proj-a-postgres-1"

func lapseWarmDiskLease(t *testing.T, store *Store, disk string) {
	t.Helper()
	mustExec(t, store, `UPDATE warm_disk_leases SET expires_at = NOW() - INTERVAL '1 second' WHERE disk = $1`, disk)
}

func TestWarmDiskLeaseGoesToOneHolderAtATime(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	token, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil || token != 1 {
		t.Fatalf("first grant: token %d, %v", token, err)
	}
	for _, holder := range []string{"waker-2", "waker-1"} {
		if _, err := store.AcquireWarmDiskLease(ctx, warmDisk, holder, time.Minute); !errors.Is(err, storage.ErrWarmDiskLeased) {
			t.Fatalf("%s took a live lease: %v", holder, err)
		}
	}
	if _, err := store.CheckWarmDiskLease(ctx, warmDisk, token); err != nil {
		t.Fatalf("check: %v", err)
	}
	other, err := store.AcquireWarmDiskLease(ctx, "proj-b/proj-b-postgres-1", "waker-2", time.Minute)
	if err != nil || other != 1 {
		t.Fatalf("another disk: token %d, %v", other, err)
	}
}

// The fencing test: a holder that stalled past its lease cannot act, renew or
// release once a later holder has the disk.
func TestWarmDiskLeaseFencesAHolderThatStalledPastItsLease(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	stale, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	lapseWarmDiskLease(t, store, warmDisk)
	if _, err := store.CheckWarmDiskLease(ctx, warmDisk, stale); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a lapsed lease still checks: %v", err)
	}
	fresh, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-2", time.Minute)
	if err != nil || fresh <= stale {
		t.Fatalf("second grant: token %d after %d, %v", fresh, stale, err)
	}
	if err := store.RenewWarmDiskLease(ctx, warmDisk, "waker-1", stale, time.Minute); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("the stale holder renewed: %v", err)
	}
	if err := store.ReleaseWarmDiskLease(ctx, warmDisk, "waker-1", stale); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("the stale holder released: %v", err)
	}
	// Even under the new holder's name, the old token is dead.
	if err := store.ReleaseWarmDiskLease(ctx, warmDisk, "waker-2", stale); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("an old token released the new lease: %v", err)
	}
	if _, err := store.CheckWarmDiskLease(ctx, warmDisk, fresh); err != nil {
		t.Fatalf("the new holder lost the disk: %v", err)
	}
}

func TestWarmDiskLeaseTokenKeepsRisingAfterARelease(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RenewWarmDiskLease(ctx, warmDisk, "waker-1", first, time.Hour); err != nil {
		t.Fatalf("renew: %v", err)
	}
	var expires time.Duration
	if err := store.DB().QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM expires_at - NOW())::bigint FROM warm_disk_leases WHERE disk = $1`, warmDisk).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if expires < 3500 {
		t.Fatalf("renewed lease ends in %d s", expires)
	}
	if err := store.RenewWarmDiskLease(ctx, warmDisk, "someone-else", first, time.Hour); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("another holder renewed with the right token: %v", err)
	}
	if err := store.ReleaseWarmDiskLease(ctx, warmDisk, "waker-1", first); err != nil {
		t.Fatalf("release: %v", err)
	}
	if _, err := store.CheckWarmDiskLease(ctx, warmDisk, first); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a released lease still checks: %v", err)
	}
	second, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil || second != first+1 {
		t.Fatalf("after release: token %d after %d, %v", second, first, err)
	}
}

func TestWarmDiskLeaseRaceHasOneWinner(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	const racers = 16
	var wg sync.WaitGroup
	results := make(chan error, racers)
	for i := range racers {
		wg.Add(1)
		go func(holder int) {
			defer wg.Done()
			_, err := store.AcquireWarmDiskLease(ctx, warmDisk, "racer-"+string(rune('a'+holder)), time.Minute)
			results <- err
		}(i)
	}
	wg.Wait()
	close(results)
	won := 0
	for err := range results {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, storage.ErrWarmDiskLeased):
			t.Errorf("racer failed oddly: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d racers hold the disk", won)
	}
}

func TestWarmDiskLeaseRefusesBadInput(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.AcquireWarmDiskLease(ctx, "", "waker", time.Minute); err == nil {
		t.Error("no disk accepted")
	}
	if _, err := store.AcquireWarmDiskLease(ctx, warmDisk, "", time.Minute); err == nil {
		t.Error("no holder accepted")
	}
	if _, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker", 0); err == nil {
		t.Error("a zero lease accepted")
	}
	if err := store.RenewWarmDiskLease(ctx, warmDisk, "waker", 1, 0); err == nil {
		t.Error("a zero renewal accepted")
	}
	if err := store.ReleaseWarmDiskLease(ctx, warmDisk, "", 1); err == nil {
		t.Error("a release with no holder accepted")
	}
}

// The Fence over the real store: a stalled holder's Guard fails once another holds the disk.
func TestWarmPoolFenceGuardsOnThePlatformDatabase(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	fence, err := warmpool.NewFence(store, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	disk := warmpool.DiskID{Namespace: "proj-a", PVC: "proj-a-postgres-1"}
	stale, err := fence.Take(ctx, disk, "waker-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fence.Guard(ctx, stale); err != nil {
		t.Fatalf("guard: %v", err)
	}
	lapseWarmDiskLease(t, store, disk.Key())
	fresh, err := fence.Take(ctx, disk, "waker-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fence.Guard(ctx, stale); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("the stalled holder still passes the guard: %v", err)
	}
	if _, err := fence.Guard(ctx, fresh); err != nil {
		t.Fatalf("the new holder fails the guard: %v", err)
	}
}

// A holder that comes back under the same name gets a new token; its old token stays dead.
func TestWarmDiskLeaseOldTokenOfTheSameHolderIsDead(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	old, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	lapseWarmDiskLease(t, store, warmDisk)
	if err := store.RenewWarmDiskLease(ctx, warmDisk, "waker-1", old, time.Minute); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a lapsed lease was renewed: %v", err)
	}
	if err := store.ReleaseWarmDiskLease(ctx, warmDisk, "waker-1", old); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("a lapsed lease was released: %v", err)
	}
	current, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil || current == old {
		t.Fatalf("re-grant: token %d after %d, %v", current, old, err)
	}
	if err := store.RenewWarmDiskLease(ctx, warmDisk, "waker-1", old, time.Minute); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("the old token renewed: %v", err)
	}
	if _, err := store.CheckWarmDiskLease(ctx, warmDisk, old); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("the old token checks: %v", err)
	}
	if err := store.ReleaseWarmDiskLease(ctx, warmDisk, "waker-1", old); !errors.Is(err, storage.ErrWarmDiskLeaseLost) {
		t.Fatalf("the old token released: %v", err)
	}
	if _, err := store.CheckWarmDiskLease(ctx, warmDisk, current); err != nil {
		t.Fatalf("the current lease was lost: %v", err)
	}
}

// The check says how long the lease has left, from the database's clock, so a
// holder can bound its Kubernetes write by it.
func TestWarmDiskLeaseCheckReturnsTheTimeLeft(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	token, err := store.AcquireWarmDiskLease(ctx, warmDisk, "waker-1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	left, err := store.CheckWarmDiskLease(ctx, warmDisk, token)
	if err != nil || left <= 50*time.Second || left > time.Minute {
		t.Fatalf("left %v, %v", left, err)
	}
}
