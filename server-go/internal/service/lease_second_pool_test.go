package service

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Eight deletions that each need the lease of an app too, while two creates hold the rest of the pool.
func TestASecondLeaseNeverWaitsForAFirst(t *testing.T) {
	shortPoolWait(t, 3*time.Second)
	pool, inner := newStandInPool(10), newStandInPool(10)
	claims := NewNestingOperationClaimer(pool.lock, inner.lock, 10)
	svc, store := pauseBesideService(t, claims, &slowPauser{}, nil)
	apps := &AppDeployService{claimer: claims, lifecycleLeaseWait: time.Second}
	pool.conns <- struct{}{}
	pool.conns <- struct{}{}
	errs := make(chan error, 8)
	var held sync.WaitGroup
	held.Add(8)
	for i := range 8 {
		id := fmt.Sprintf("d%d", i)
		addProject(t, store, "", id, ownOrg(i), "ACTIVE")
		go func() {
			errs <- svc.PauseForDeletion(context.Background(), id, func(ctx context.Context) error {
				held.Done()
				held.Wait() // all eight hold their first
				release, err := apps.holdAppForLifecycle(ctx, id, "app", OperationPause)
				if err == nil {
					release()
				}
				return err
			})
		}()
	}
	for range 8 {
		select {
		case err := <-errs:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("they wait for each other")
		}
	}
}

// Eight deletions of five apps each, times at a tenth: an app stops in 3 s, an app waits 18 s for its lease, and
// another customer's short lock (a secret, disk room, a backup's name) 3 s.
func TestDeletionsLeaveTheInnerPoolToOthers(t *testing.T) {
	shortPoolWait(t, 9*time.Second)
	outer, inner := newStandInPool(10), newStandInPool(10)
	outer.wait, inner.wait = 200*time.Millisecond, 200*time.Millisecond
	claims := NewNestingOperationClaimer(outer.lock, inner.lock, 10)
	apps := &AppDeployService{claimer: claims, deployLeaseWait: 3 * time.Second, lifecycleLeaseWait: 18 * time.Second}
	var refused atomic.Int32
	var stops sync.WaitGroup
	for d := range 8 {
		project := fmt.Sprintf("d%d", d)
		ctx := watchLease(context.Background())
		release, ok, err := claims.Claim(ctx, project, OperationPause)
		if err != nil || !ok {
			t.Fatal(ok, err)
		}
		defer release()
		for a := range 5 {
			stops.Add(1)
			go func() {
				defer stops.Done()
				end, err := apps.holdAppForLifecycle(ctx, project, fmt.Sprintf("a%d", a), OperationPause)
				if err != nil {
					refused.Add(1)
					return
				}
				time.Sleep(3 * time.Second)
				end()
			}()
		}
	}
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	unlock, err := storage.HoldWait(context.Background(), inner.lock(1), 3*time.Second, 50*time.Millisecond)
	if err != nil {
		t.Errorf("another customer's short lock is refused: %v", err)
	} else {
		unlock()
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("another customer's short lock waited %s for the apps of the deletions", took)
	}
	stops.Wait()
	if n := refused.Load(); n > 0 {
		t.Errorf("%d of 40 apps could not be stopped, so their deletions are given up", n)
	}
}

// A second lease whose caller left, or that finds no room among the second leases, holds nothing.
func TestAWaitForASecondLeaseEndsWithItsCaller(t *testing.T) {
	inner := newStandInPool(10)
	claims := NewNestingOperationClaimer(newStandInPool(10).lock, inner.lock, 3)
	ctx := watchLease(context.Background())
	first, _, err := claims.Claim(ctx, "project", OperationDeletion)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	app, _, err := claims.Claim(ctx, "app1", OperationPause)
	if err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, ok, err := claims.Claim(gone, "app2", OperationPause); ok || err == nil {
		t.Errorf("got in beyond the room for second leases: %v %v", ok, err)
	}
	app()
	app() // giving a lease back twice frees one place only
	again, ok, err := claims.Claim(ctx, "app2", OperationPause)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	again()
	if n := len(inner.conns); n != 0 {
		t.Errorf("%d second leases left", n)
	}
}

type nestSeen struct{ holds bool }

func (n *nestSeen) RemoveAllOf(ctx context.Context, _, _ string) error {
	n.holds = holdsLease(ctx)
	return nil
}
func (n *nestSeen) RemoveAllInProject(context.Context, string) error { return nil }

// An app's own delete holds its lease while it takes the ones of its previews' apps.
func TestDeletingAnAppTakesItsPreviewsLeasesFromTheInnerPool(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	seen := &nestSeen{}
	f.svc.previews = seen
	if err := f.svc.DeleteApp(context.Background(), f.app.ProjectID, f.app.ID, true); err != nil {
		t.Log(err)
	}
	if !seen.holds {
		t.Error("the second lease comes from the first pool")
	}
}
