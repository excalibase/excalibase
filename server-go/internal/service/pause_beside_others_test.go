package service

import (
	"context"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type lifecycleWay func(ctx context.Context, svc *PauseService, id string, tell func(error)) error

func noApps(context.Context) error { return nil }

var lifecycleWays = map[string]lifecycleWay{
	"Pause": func(ctx context.Context, s *PauseService, id string, tell func(error)) error {
		tell(s.Pause(ctx, id, "manual"))
		return nil
	},
	"Resume": func(ctx context.Context, s *PauseService, id string, tell func(error)) error {
		tell(s.Resume(ctx, id))
		return nil
	},
	"PauseForDeletion": func(ctx context.Context, s *PauseService, id string, tell func(error)) error {
		tell(s.PauseForDeletion(ctx, id, noApps))
		return nil
	},
	"StartPause": func(ctx context.Context, s *PauseService, id string, tell func(error)) error {
		_, err := s.StartPause(ctx, id, "manual", tell)
		return err
	},
	"StartResume": func(ctx context.Context, s *PauseService, id string, tell func(error)) error {
		_, err := s.StartResume(ctx, id, tell)
		return err
	},
	"StartPauseForDeletion": func(ctx context.Context, s *PauseService, id string, tell func(error)) error {
		_, err := s.StartPauseForDeletion(ctx, id, noApps, tell)
		return err
	},
}

// One project stands still in its last backup; another customer's project is served.
func TestAnotherProjectDoesNotWaitForAStuckBackup(t *testing.T) {
	for _, kind := range []string{"postgres", "mysql", "documentdb"} {
		for how, way := range lifecycleWays {
			t.Run(kind+" "+how, func(t *testing.T) {
				t.Parallel()
				besideAStuckBackup(t, kind, how, way)
			})
		}
	}
}

func besideAStuckBackup(t *testing.T, kind, how string, way lifecycleWay) {
	end := make(chan struct{})
	svc, store := pauseBesideService(t, nil, &slowPauser{}, stuckBackups{map[string]chan struct{}{"a": end}})
	addProject(t, store, kind, "a", "one", "ACTIVE")
	from, to := "ACTIVE", "PAUSED"
	if how == "Resume" || how == "StartResume" {
		from, to = to, from
	}
	addProject(t, store, kind, "b", "two", from)
	stuck := make(chan struct{})
	if _, err := svc.StartPause(context.Background(), "a", "manual", func(error) { close(stuck) }); err != nil {
		t.Fatal(err)
	}
	defer func() { close(end); <-stuck }()
	time.Sleep(50 * time.Millisecond)
	done := make(chan error, 1)
	tell := func(err error) { done <- err }
	go func() {
		if err := way(context.Background(), svc, "b", tell); err != nil {
			tell(err)
		}
	}()
	select {
	case err := <-done:
		if err != nil || projectState(store, "b") != to {
			t.Errorf("%v, reads %s", err, projectState(store, "b"))
		}
	case <-time.After(5 * time.Second):
		t.Error("waits for another customer's project")
	}
}

// A lock in PauseService itself would make every project wait for one.
func TestPauseServiceHasNoLockForAllProjects(t *testing.T) {
	of := reflect.TypeOf(PauseService{})
	for i := range of.NumField() {
		switch of.Field(i).Type {
		case reflect.TypeOf(sync.Mutex{}), reflect.TypeOf(sync.RWMutex{}), reflect.TypeOf(&sync.Mutex{}), reflect.TypeOf(&sync.RWMutex{}):
			t.Errorf("PauseService.%s is one lock for all projects", of.Field(i).Name)
		}
	}
}

func TestAnotherCustomersResumeBesideAHangingPass(t *testing.T) {
	l := newCutLab(t, domain.StatusPausing)
	if err := l.files.Create(&domain.DatabaseInstance{ProjectID: "second", OrgID: "other", Namespace: "n",
		DeploymentMode: domain.ModeK8s, Status: "PAUSED"}); err != nil {
		t.Fatal(err)
	}
	hangs, end := make(chan struct{}), make(chan struct{})
	first := true
	s := l.server(&dyingServer{onDo: func(what string) {
		if what == "database off" && first {
			first = false
			close(hangs)
			<-end
		}
	}})
	over := make(chan struct{})
	go func() { defer close(over); passNow(l.files, s).RunOnce(context.Background()) }()
	<-hangs
	defer func() { close(end); <-over }()
	done := make(chan error, 1)
	go func() {
		if _, err := s.StartResume(context.Background(), "second", func(err error) { done <- err }); err != nil {
			done <- err
		}
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(3 * time.Second):
		t.Error("another customer's resume waits for the hanging pause of the pass")
	}
}

func TestThePassGoesPastALiveRun(t *testing.T) {
	end := make(chan struct{})
	p := &slowPauser{hang: map[string]chan struct{}{"a": end}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(newStandInPool(10).lock), p, nil)
	addProject(t, store, "", "a", "one", "ACTIVE")
	addProject(t, store, "", "z", "two", "RESUMING")
	stuck := make(chan struct{})
	go func() { _ = svc.Pause(context.Background(), "a", "manual"); close(stuck) }()
	time.Sleep(200 * time.Millisecond)
	over := make(chan struct{})
	go func() { passNow(store, svc).RunOnce(context.Background()); close(over) }()
	defer func() { close(end); <-stuck; <-over }()
	select {
	case <-over:
		if got := projectState(store, "z"); got != "ACTIVE" {
			t.Errorf("the other customer's project reads %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Errorf("the pass stands behind the live pause; the other project reads %s", projectState(store, "z"))
	}
}

// One organisation's share is full of pauses that never end and five more of its projects wait for the pass.
func TestThePassGoesPastAFullShare(t *testing.T) {
	p := &slowPauser{hang: map[string]chan struct{}{}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(newStandInPool(10).lock), p, nil)
	for i := range 5 {
		addProject(t, store, "", fmt.Sprintf("m%d", i), "big", "PAUSING")
	}
	addProject(t, store, "", "z", "two", "RESUMING")
	longRuns(t, p, store, svc, 5, oneOrg)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	passNow(store, svc).look(ctx, false)
	if got := projectState(store, "z"); got != "ACTIVE" || time.Since(start) > 15*time.Second {
		t.Errorf("after %s the other customer's project reads %s", time.Since(start), got)
	}
}

// A pass that found no lease has not tried: it looks again at once, not after its back-off.
func TestThePassTriesAgainAfterAFullPool(t *testing.T) {
	shortPoolWait(t, 300*time.Millisecond)
	pool := newStandInPool(1)
	pool.wait = 50 * time.Millisecond
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(pool.lock), &slowPauser{}, nil)
	addProject(t, store, "", "z", "two", "RESUMING")
	w := passNow(store, svc)
	pool.conns <- struct{}{}
	w.RunOnce(context.Background())
	<-pool.conns
	w.RunOnce(context.Background())
	if got := projectState(store, "z"); got != "ACTIVE" {
		t.Errorf("reads %s", got)
	}
}

func TestOthersPassTenEndlessBackupsOfOneCustomer(t *testing.T) {
	p := &slowPauser{hang: map[string]chan struct{}{}}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(newStandInPool(10).lock), p, nil)
	longRuns(t, p, store, svc, 10, oneOrg)
	addProject(t, store, "", "b", "two", "PAUSED")
	if err, ok := finishesWithin(2*time.Second, func() error { return svc.Resume(context.Background(), "b") }); err != nil || !ok {
		t.Errorf("%v served=%v", err, ok)
	}
}

// Ten long pauses asked in Studio, at a thirtieth of the real time: every one is taken and ends PAUSED.
func TestLongPausesFromStudioAreAllTaken(t *testing.T) {
	for name, org := range map[string]func(int) string{"one customer": oneOrg, "ten customers": ownOrg} {
		t.Run(name, func(t *testing.T) { longStudioPauses(t, org) })
	}
}

func longStudioPauses(t *testing.T, org func(int) string) {
	shortPoolWait(t, 3*time.Second)
	pool := newStandInPool(10)
	pool.wait = 67 * time.Millisecond
	p := &slowPauser{before: func(string) { time.Sleep(4 * time.Second) }}
	svc, store := pauseBesideService(t, NewAdvisoryOperationClaimer(pool.lock), p, nil)
	ctx, stop := context.WithCancel(context.Background())
	var pass, clicks sync.WaitGroup
	pass.Add(1)
	w := passNow(store, svc)
	go func() {
		defer pass.Done()
		for ctx.Err() == nil {
			time.Sleep(time.Second)
			w.look(ctx, false)
		}
	}()
	var refused atomic.Int64
	for i := range 10 {
		id := fmt.Sprintf("a%d", i)
		addProject(t, store, "", id, org(i), "ACTIVE")
		clicks.Add(1)
		go func() {
			defer clicks.Done()
			if _, err := svc.StartPause(context.Background(), id, "manual", nil); err != nil {
				refused.Add(1)
				t.Log(err)
			}
		}()
	}
	clicks.Wait()
	open := notPausedAfter(store, 10, 50*time.Second)
	stop()
	pass.Wait()
	if refused.Load() > 0 || open > 0 {
		t.Errorf("%d refused, %d never paused", refused.Load(), open)
	}
	// The last run gives its lease back just after it wrote PAUSED.
	for start := time.Now(); len(pool.conns) != 0 && time.Since(start) < 5*time.Second; {
		time.Sleep(50 * time.Millisecond)
	}
	if n := len(pool.conns); n != 0 {
		t.Errorf("%d leases left", n)
	}
}

// notPausedAfter waits until a0..a(n-1) are all PAUSED, and counts the ones that are not when the time is up.
func notPausedAfter(store storage.InstanceStore, n int, within time.Duration) int {
	open := n
	for start := time.Now(); open > 0 && time.Since(start) < within; {
		time.Sleep(200 * time.Millisecond)
		open = 0
		for i := range n {
			if projectState(store, fmt.Sprintf("a%d", i)) != "PAUSED" {
				open++
			}
		}
	}
	return open
}

type countedSlots struct{ p *slowPauser }

// Ten pod slots, eight taken; a database that is up holds two.
func (s countedSlots) GetClusterCapacity(context.Context) (k8s.ClusterCapacity, error) {
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	in, used := map[string]int64{}, int64(8)
	for id, up := range s.p.up {
		if up {
			in["ns-"+id] = 2
			used += 2
		}
	}
	return k8s.ClusterCapacity{AllocatablePods: 10, Pods: used, PodsIn: in, DatabasePodsIn: in}, nil
}

// Room for one resume, two at once: one starts, the other is told.
func TestTheSecondResumeCountsTheFirstOnesPods(t *testing.T) {
	for _, form := range []string{"Resume", "StartResume"} {
		t.Run(form, func(t *testing.T) {
			p := &slowPauser{before: func(string) { time.Sleep(300 * time.Millisecond) }}
			svc, store := pauseBesideService(t, nil, p, nil)
			svc.SetPodSlots(countedSlots{p}, nil)
			errs := make(chan error, 2)
			for i := range 2 {
				id := fmt.Sprintf("s%d", i)
				addProject(t, store, "", id, "o"+id, "PAUSED")
				go func() {
					if err := lifecycleWays[form](context.Background(), svc, id, func(e error) { errs <- e }); err != nil {
						errs <- err
					}
				}()
			}
			if a, b := <-errs, <-errs; (a == nil) == (b == nil) {
				t.Errorf("started %d: %v / %v", p.starts, a, b)
			}
		})
	}
}
