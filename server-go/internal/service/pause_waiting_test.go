package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The caller leaves while it waits for the turn, a place or a lease: the wait ends and nothing is left.
func TestACallerThatLeavesLeavesNothing(t *testing.T) {
	for _, at := range []string{"turn", "place", "lease"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			callerLeaves(t, at)
		})
	}
}

func callerLeaves(t *testing.T, at string) {
	pool := newStandInPool(10)
	p := &slowPauser{hang: map[string]chan struct{}{}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(pool.lock), p, nil)
	addProject(t, store, "", "b", "two", "PAUSED")
	release := occupy(t, at, pool, svc, store, p)
	time.Sleep(200 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 1)
	go func() { got <- svc.Resume(ctx, "b") }()
	time.Sleep(300 * time.Millisecond)
	cancel()
	select {
	case err := <-got:
		if !errors.Is(err, storage.ErrPoolBusy) {
			t.Errorf("answered %v", err)
		}
	case <-time.After(time.Second):
		t.Error("still waits a second after its caller left")
	}
	if at != "turn" && projectState(store, "b") != "PAUSED" {
		t.Errorf("reads %s", projectState(store, "b"))
	}
	release()
	time.Sleep(700 * time.Millisecond)
	if at != "turn" && p.isUp("b") {
		t.Error("resumed for a caller that had left")
	}
	if err, ok := finishesWithin(3*time.Second, func() error { return svc.Resume(context.Background(), "b") }); err != nil || !ok {
		t.Errorf("a later resume: %v ended=%v", err, ok)
	}
	if n := len(pool.conns); n != 0 {
		t.Errorf("%d leases left", n)
	}
}

// Studio leaves while its order waits for a place: nothing is recorded.
func TestAStudioCallerThatLeavesRecordsNothing(t *testing.T) {
	p := &slowPauser{hang: map[string]chan struct{}{}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(newStandInPool(10).lock), p, nil)
	longRuns(t, p, store, svc, 5, oneOrg)
	addProject(t, store, "", "b", "big", "ACTIVE")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started, err := svc.StartPause(ctx, "b", "manual", nil)
	if started || !errors.Is(err, storage.ErrPoolBusy) || projectState(store, "b") != "ACTIVE" {
		t.Errorf("started=%v err=%v reads %s", started, err, projectState(store, "b"))
	}
}

// Turn, place and lease share one limit in Studio (4 s here): a place frees after 2.5 s, a lease never does.
func TestStudioHasOneLimitForTurnPlaceAndLease(t *testing.T) {
	shortPoolWait(t, 4*time.Second)
	pool, full := newStandInPool(10), newStandInPool(0)
	end := make(chan struct{})
	p := &slowPauser{hang: map[string]chan struct{}{}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(func(key int64) storage.LeaderLock {
		if key == projectLifecycleLockKey("b") {
			return full.lock(key) // whoever gives a lease back, somebody else takes it
		}
		return pool.lock(key)
	}), p, nil)
	addProject(t, store, "", "b", "two", "PAUSED")
	var runs sync.WaitGroup
	for i := range 8 {
		p.hang[fmt.Sprintf("a%d", i)] = end
	}
	for i := range 8 {
		id := fmt.Sprintf("a%d", i)
		addProject(t, store, "", id, ownOrg(i), "PAUSED")
		runs.Add(1)
		go func() { defer runs.Done(); _ = svc.Resume(context.Background(), id) }()
	}
	defer runs.Wait()
	time.Sleep(200 * time.Millisecond)
	go func() { time.Sleep(2500 * time.Millisecond); close(end) }()
	start := time.Now()
	_, err := svc.StartResume(context.Background(), "b", nil)
	took := time.Since(start)
	if !errors.Is(err, storage.ErrPoolBusy) || took > 5*time.Second || took < 3*time.Second || projectState(store, "b") != "PAUSED" {
		t.Errorf("%v after %s, reads %s", err, took, projectState(store, "b"))
	}
}

// What fails to begin, or panics, gives everything back.
func TestAFailedStartKeepsNoTurnPlaceOrRoom(t *testing.T) {
	pool := newStandInPool(10)
	p := &slowPauser{}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(pool.lock), p, nil)
	addProject(t, store, "", "b", "two", "PAUSED")
	p.before = func(string) { panic("a step broke") }
	for i := range 20 {
		_ = svc.Resume(context.Background(), "nobody")
		_, _ = svc.StartResume(context.Background(), "nobody", nil)
		if i < 10 {
			func() {
				defer func() { _ = recover() }()
				_ = svc.Resume(context.Background(), "b")
			}()
		}
	}
	p.before = nil
	err, ok := finishesWithin(2*time.Second, func() error { return svc.Resume(context.Background(), "b") })
	if err != nil || !ok || len(pool.conns) != 0 {
		t.Errorf("%v ended=%v, %d leases left", err, ok, len(pool.conns))
	}
}

// One project, six orders at once: all served, one after the other.
func TestOrdersForOneProjectWaitTheirTurn(t *testing.T) {
	var at, most atomic.Int32
	p := &slowPauser{before: func(string) {
		most.Store(max(most.Load(), at.Add(1)))
		time.Sleep(100 * time.Millisecond)
		at.Add(-1)
	}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(newStandInPool(10).lock), p, nil)
	addProject(t, store, "", "b", "two", "PAUSED")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if i%2 == 0 {
				err = svc.Pause(context.Background(), "b", "manual")
			} else {
				err = svc.Resume(context.Background(), "b")
			}
			if err != nil {
				t.Errorf("order %d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	if (projectState(store, "b") == "ACTIVE") != p.isUp("b") || most.Load() != 1 {
		t.Errorf("reads %s, up %v, %d at once", projectState(store, "b"), p.isUp("b"), most.Load())
	}
}

// Its own backup is stuck: Studio reads busy at once, the API waits its turn and is served.
func TestADeleteBesideItsOwnStuckPause(t *testing.T) {
	end := make(chan struct{})
	svc, store := pauseBesideService(t, nil, &slowPauser{}, stuckBackups{map[string]chan struct{}{"a": end}})
	addProject(t, store, "", "a", "one", "ACTIVE")
	if _, err := svc.StartPause(context.Background(), "a", "manual", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	err, ok := finishesWithin(time.Second, func() error {
		_, err := svc.StartPauseForDeletion(context.Background(), "a", noApps, nil)
		return err
	})
	if !ok || !errors.Is(err, ErrProjectOperationRunning) {
		t.Errorf("Studio: %v ended=%v", err, ok)
	}
	api := make(chan error, 1)
	go func() { api <- svc.PauseForDeletion(context.Background(), "a", noApps) }()
	select {
	case err := <-api:
		t.Errorf("the API did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(end)
	if err := <-api; err != nil {
		t.Error(err)
	}
}

// besideOthers runs 14 resumes of 14 customers beside creates that were first, and one create after them.
func besideOthers(t *testing.T, form string, others int, lateOnly bool) {
	pool := newStandInPool(10)
	pool.wait = 100 * time.Millisecond
	claims := NewAdvisoryOperationClaimer(pool.lock)
	p := &slowPauser{before: func(string) { time.Sleep(400 * time.Millisecond) }}
	svc, store := pauseBesideService(t, claims, p, nil)
	prov := &ProvisioningService{store: store}
	prov.SetOperationClaimer(claims)
	var wg sync.WaitGroup
	create := func(id string, checked bool) {
		defer wg.Done()
		release, err := prov.holdCreate(context.Background(), id)
		if err != nil {
			if checked {
				t.Errorf("create %s refused: %v", id, err)
			}
			return
		}
		time.Sleep(2 * time.Second)
		release()
	}
	for i := range others {
		wg.Add(1)
		go create(fmt.Sprintf("c%d", i), !lateOnly)
	}
	time.Sleep(50 * time.Millisecond)
	for i := range 14 {
		id := fmt.Sprintf("b%d", i)
		addProject(t, store, "", id, ownOrg(i), "PAUSED")
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if form == "Resume" {
				err = svc.Resume(context.Background(), id)
			} else {
				_, err = svc.StartResume(context.Background(), id, nil)
			}
			if err != nil && !lateOnly {
				t.Errorf("resume %s refused: %v", id, err)
			}
		}()
	}
	time.Sleep(50 * time.Millisecond)
	wg.Add(1)
	go create("late", true)
	wg.Wait()
}

func TestManyResumesBesideOtherLeasesAreAllServed(t *testing.T) {
	for _, form := range []string{"Resume", "StartResume"} {
		for _, others := range []int{3, 5} {
			t.Run(fmt.Sprintf("%s %d", form, others), func(t *testing.T) {
				t.Parallel()
				besideOthers(t, form, others, false)
			})
		}
	}
}

// The other way round: the create that comes after the resumes is the one judged.
func TestACreateIsServedBesideManyResumes(t *testing.T) {
	for _, form := range []string{"Resume", "StartResume"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			besideOthers(t, form, 2, true)
		})
	}
}

// The places follow the size of the lease pool, and the smallest pool still has one.
func TestThePlacesAreFewerThanTheLeasePool(t *testing.T) {
	for conns, places := range map[int]int{1: 1, 3: 1, 10: 8, 25: 23} {
		s := &PauseService{}
		s.SetLeaseConns(conns)
		if got := cap(s.places.all); got != places || s.places.part < 1 || s.places.part > got {
			t.Errorf("%d connections: %d places, %d for one organisation", conns, got, s.places.part)
		}
	}
}

// occupy takes what the next resume of "b" will wait for, and returns what frees it.
func occupy(t *testing.T, at string, pool *standInPool, svc *PauseService, store storage.InstanceStore, p *slowPauser) func() {
	t.Helper()
	end := make(chan struct{})
	free := sync.OnceFunc(func() { close(end) })
	switch at {
	case "turn":
		p.hang["b"] = end
		go func() { _ = svc.Resume(context.Background(), "b") }()
	case "place":
		for i := range 8 {
			p.hang[fmt.Sprintf("a%d", i)] = end
		}
		for i := range 8 {
			id := fmt.Sprintf("a%d", i)
			addProject(t, store, "", id, ownOrg(i), "PAUSED")
			go func() { _ = svc.Resume(context.Background(), id) }()
		}
	case "lease":
		for range 10 {
			pool.conns <- struct{}{}
		}
		return func() {
			for range 10 {
				<-pool.conns
			}
		}
	}
	return free
}
