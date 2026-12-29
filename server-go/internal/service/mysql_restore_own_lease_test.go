package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// EXC-1395: somebody holding the project's lease says nothing about the run's own.

// sharedLease is the one lease as the other platform copy sees it: it holds it for as long as it works.
type sharedLease struct{ w *inPlaceWorld }

func (l sharedLease) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	if l.w.held || l.w.leaseHeld {
		return nil, false, nil
	}
	l.w.leaseHeld = true
	return func() { l.w.mu.Lock(); l.w.leaseHeld = false; l.w.mu.Unlock() }, true, nil
}

// passStore is the platform database as the other copy's pass meets it: an older list, or a refused write.
type passStore struct {
	storage.InstanceStore
	list     []*domain.DatabaseInstance
	markFail bool
}

func (s *passStore) FindAll() ([]*domain.DatabaseInstance, error) {
	if s.list != nil {
		return s.list, nil
	}
	return s.InstanceStore.FindAll()
}

func (s *passStore) RecordRestoreInterrupted(id, step, reason string) error {
	if s.markFail {
		return errInjectedStop
	}
	return s.InstanceStore.RecordRestoreInterrupted(id, step, reason)
}

// busyPass is the other copy's pass, stopped after the database takes writes and before its last cluster
// write, still holding the lease.
type busyPass struct {
	opened, goOn, done chan struct{}
	stopped            bool
	updates            int
}

func (p *busyPass) start(t *testing.T, o openedLab, w *realWorld, store *passStore) {
	t.Helper()
	w.loseLease()
	go func() {
		defer close(p.done)
		s := NewProvisioningService(store, nil, nil)
		s.SetOperationClaimer(sharedLease{o.inPlaceWorld})
		s.SetRestoreWriteResumer(w.ResumeWrites)
		s.RecoverInterruptedInPlaceRestores(context.Background())
	}()
	select {
	case <-p.opened:
		p.stopped = true
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Error("the pass is stuck")
	}
}

// hold stops the pass at its second cluster write: the first is its mark.
func (p *busyPass) hold(call string) bool {
	if p.stopped || !strings.HasPrefix(call, "update mysql") {
		return false
	}
	if p.updates++; p.updates != 2 {
		return false
	}
	close(p.opened)
	<-p.goOn
	return true
}

// removesNothingOpened runs a restore beside such a pass, started before the n-th call of the replace.
func removesNothingOpened(t *testing.T, copies int64, n int, way string) {
	t.Helper()
	o, w := newRealWorld(t, copies)
	store := &passStore{InstanceStore: w.instances, markFail: way == "mark fails"}
	p := &busyPass{opened: make(chan struct{}), goOn: make(chan struct{}), done: make(chan struct{})}
	started, seen := false, 0
	start := func() { started = true; p.start(t, o, w, store) }
	switch way {
	case "old list":
		w.onBackup = func() {
			row := *stopRowOf(t, o.inPlaceWorld)
			store.list = []*domain.DatabaseInstance{&row}
		}
	case "during the copy":
		w.onBackup = start
	}
	uid := w.lab.mock.CRDs[sourceClusterKey].GetUID()
	w.kube.before = func(call string) {
		if started {
			p.hold(call)
			return
		}
		if restoreSteps(o.inPlaceWorld, "replace") == 0 {
			return
		}
		if seen++; seen == n {
			start()
		}
	}
	err := w.run(o)
	left := w.lab.mock.CRDs[sourceClusterKey]
	lost := left == nil || left.GetUID() != uid || k8s.ShutForRestore(left)
	close(p.goOn)
	if started {
		<-p.done
	}
	if !p.stopped {
		t.Fatalf("setup: the pass never opened the database, answer %v", err)
	}
	if lost || err == nil {
		t.Fatalf("the open database was removed, removals %d, answer %v", w.removals(), err)
	}
}

func TestAPassHoldingTheLeaseLosesNothing(t *testing.T) {
	for _, way := range []string{"plain", "old list", "mark fails", "during the copy"} {
		for _, copies := range []int64{1, 3} {
			calls := callsUpToRemoval(t, copies)
			if way == "during the copy" {
				calls = 1
			}
			for n := 1; n <= calls; n++ {
				t.Run(fmt.Sprintf("%s/copies %d/call %d", way, copies, n), func(t *testing.T) {
					removesNothingOpened(t, copies, n, way)
				})
			}
		}
	}
}

// The lease goes while MOCO loads the dump: another copy may restore again meanwhile and let customers in.
func TestALeaseLostDuringTheLoadWritesNothingMore(t *testing.T) {
	for _, opened := range []bool{false, true} {
		t.Run(fmt.Sprintf("the other copy opened its own %v", opened), func(t *testing.T) { loseLeaseInTheLoad(t, opened) })
	}
}

func loseLeaseInTheLoad(t *testing.T, opened bool) {
	t.Helper()
	o, w := newRealWorld(t)
	applied, lostAt := false, -1
	w.kube.before = func(call string) {
		if applied && lostAt < 0 && strings.HasPrefix(call, "get mysqlclusters") {
			w.loseLease()
			lostAt = w.pod.count()
			if opened {
				w.openedByTheOtherCopy()
			}
		}
		applied = applied || call == "apply mysqlclusters" && w.removals() > 0
	}
	err := w.run(o)
	if lostAt < 0 || w.pod.count() != lostAt {
		t.Fatalf("lost at %d, batches %d, answer %v", lostAt, w.pod.count(), err)
	}
}

// openedByTheOtherCopy puts an open database that another copy made where the run's own was.
func (w *realWorld) openedByTheOtherCopy() {
	live, _ := k8s.WithoutRestoreShut(w.lab.mock.CRDs[sourceClusterKey])
	live.SetUID("made-by-the-other-copy")
	w.lab.mock.CRDs[sourceClusterKey] = live
}

func (p *oneCopyPod) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.batches)
}

// Each claimer answers for the very lease it handed out: released, or taken again, is a no.
func TestAClaimSaysWhetherItsOwnLeaseIsStillHeld(t *testing.T) {
	claimers := map[string]ProjectOperationClaimer{
		"one process":   NewInProcessOperationClaimer(),
		"advisory lock": NewAdvisoryOperationClaimer(locktest.NewSource().Lock),
	}
	for name, claimer := range claimers {
		t.Run(name, func(t *testing.T) {
			first := watchLease(context.Background())
			release, got, err := claimer.Claim(first, "proj-a", OperationRestore)
			if err != nil || !got || !ownLeaseAlive(first) {
				t.Fatalf("claim %v %v, alive %v", got, err, ownLeaseAlive(first))
			}
			release()
			second := watchLease(context.Background())
			again, got, err := claimer.Claim(second, "proj-a", OperationRestore)
			if err != nil || !got {
				t.Fatalf("claim again %v %v", got, err)
			}
			defer again()
			if ownLeaseAlive(first) || !ownLeaseAlive(second) {
				t.Fatalf("first alive %v, second %v", ownLeaseAlive(first), ownLeaseAlive(second))
			}
		})
	}
}

// A later claim of the same run, of this or another project, does not replace the run's own.
func TestTheFirstLeaseOfARunStands(t *testing.T) {
	claimer := NewInProcessOperationClaimer()
	ctx := watchLease(context.Background())
	release, _, _ := claimer.Claim(ctx, "proj-a", OperationRestore)
	release()
	other, _, _ := claimer.Claim(ctx, "proj-a", OperationRestore)
	defer other()
	if ownLeaseAlive(ctx) {
		t.Fatal("a later lease was taken for the run's own")
	}
}

func TestALeaseNobodyRecordedOrAnswersForIsNotHeld(t *testing.T) {
	if ownLeaseAlive(context.Background()) || ownLeaseAlive(watchLease(context.Background())) {
		t.Fatal("alive without a lease on record")
	}
	release := make(chan struct{})
	defer close(release)
	start := time.Now()
	if answerWithin(context.Background(), 50*time.Millisecond, false, func(context.Context) bool { <-release; return true }) {
		t.Fatal("alive without an answer")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the question was waited for")
	}
}

// A run that was cancelled does not end its lease's session by asking about it.
func TestTheLeaseIsNotAskedWithACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(watchLease(context.Background()))
	noteLease(ctx, func(asked context.Context) bool { return asked.Err() == nil })
	cancel()
	if !ownLeaseAlive(ctx) {
		t.Fatal("asked with the caller's cancellation")
	}
}

type hungRows struct {
	storage.InstanceStore
	until chan struct{}
}

func (s *hungRows) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	<-s.until
	return s.InstanceStore.FindByProjectID(id)
}

func TestAReadOfTheRowThatHangsIsNotWaitedFor(t *testing.T) {
	o, w := newRealWorld(t)
	ctx := watchLease(context.Background())
	noteLease(ctx, func(context.Context) bool { return true })
	inst := stopRowOf(t, o.inPlaceWorld)
	inst.RollbackLog, _ = withWritesStopped(inst.RollbackLog, "run-1")
	until := make(chan struct{})
	defer close(until)
	o.restorer.instances = &hungRows{InstanceStore: w.instances, until: until}
	defer func(was time.Duration) { rowReadLimit = was }(rowReadLimit)
	rowReadLimit = 50 * time.Millisecond
	if err := o.restorer.stillHeld(ctx, inst); !errors.Is(err, errRunLost) || errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("want a lost run that is asked again, got %v", err)
	}
}

// A cluster a pass began to open is not removed, whatever its stop note says.
func TestAClusterMarkedReopeningIsNotRemoved(t *testing.T) {
	o, w := newRealWorld(t)
	ctx := watchLease(context.Background())
	if _, _, err := o.inPlaceWorld.HoldForInPlaceRestore(ctx, "proj-a"); err != nil {
		t.Fatal(err)
	}
	w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(k8s.WithClusteringStopped(w.lab.mock.CRDs[sourceClusterKey]), "pass-1")
	err := w.lab.adapter.ReplaceDatabase(o.restorer.withRunGuard(ctx, stopRowOf(t, o.inPlaceWorld)), w.lab.source,
		map[string]interface{}{mysqlRestorePointKey: "2026-10-11T06:00:00Z"})
	if !errors.Is(err, errDatabaseNotShut) || w.removals() != 0 {
		t.Fatalf("removed %d times, answer %v", w.removals(), err)
	}
}

// The mark a dead pass left does not stop the next restore.
func TestARestoreAfterAPassLeftItsMarkRuns(t *testing.T) {
	o, w := newRealWorld(t)
	w.lab.mock.CRDs[sourceClusterKey] = k8s.WithWritesReopening(w.lab.mock.CRDs[sourceClusterKey], "pass-1")
	if err := w.run(o); err != nil || w.removals() != 1 {
		t.Fatalf("removed %d times, answer %v", w.removals(), err)
	}
	requireRunning(t, o)
}

// losingRun loses its lease as one step ends: the rebuild, the passwords, or the sign-ins.
type losingRun struct {
	InPlaceProjects
	*realWorld
	after         string
	did           []string
	batchesAtLoss int
}

func (l *losingRun) lose(step string) {
	l.did = append(l.did, step)
	if step == l.after {
		l.loseLease()
		l.batchesAtLoss = l.pod.count()
	}
}

func (l *losingRun) ReplaceDatabase(ctx context.Context, i *domain.DatabaseInstance, target map[string]interface{}) error {
	err := l.realWorld.ReplaceDatabase(ctx, i, target)
	l.lose("rebuild")
	return err
}

func (l *losingRun) ReapplyAccess(context.Context, *domain.DatabaseInstance) error {
	l.lose("passwords")
	return nil
}

func (l *losingRun) EndAppSignIns(context.Context, *domain.DatabaseInstance) error {
	l.lose("sign-ins")
	return nil
}

// Nothing more is done to the rebuilt database by a run that lost its lease: no password set back, no sign-in
// ended, and it is not made read-only for its opening.
func TestALeaseLostAfterTheRebuildChangesNothingMore(t *testing.T) {
	for after, done := range map[string]string{"rebuild": "rebuild", "passwords": "rebuild,passwords",
		"sign-ins": "rebuild,passwords,sign-ins"} {
		t.Run(after, func(t *testing.T) {
			o, w := newRealWorld(t)
			l := &losingRun{InPlaceProjects: o.restorer.projects, realWorld: w, after: after}
			o.restorer.projects = l
			err := o.restorer.Restore(context.Background(), l, "proj-a", restoreAt())
			var outcome *InPlaceRestoreError
			if !errors.As(err, &outcome) || outcome.Public == RestoreNotStarted {
				t.Fatalf("answer %v", err)
			}
			if got := strings.Join(l.did, ","); got != done || w.pod.count() != l.batchesAtLoss {
				t.Fatalf("done %s, batches %d after the %d at the loss", got, w.pod.count(), l.batchesAtLoss)
			}
		})
	}
}
