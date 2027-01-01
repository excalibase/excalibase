package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// cutServing is the apps and sites of a project on a server that may be lost at any of its steps.
type cutServing struct {
	*keptServing
	*dyingServer
}

func (c cutServing) MarkAppsForDeletion(ctx context.Context, id string) error {
	err := c.keptServing.MarkAppsForDeletion(ctx, id)
	c.do("apps marked")
	return err
}

func (c cutServing) StopProjectWorkloads(ctx context.Context, id string) error {
	err := c.keptServing.StopProjectWorkloads(ctx, id)
	c.do("apps stopped")
	return err
}

func (c cutServing) RestartFunctionRuntime(ctx context.Context, id string) error {
	err := c.keptServing.RestartFunctionRuntime(ctx, id)
	c.do("functions on")
	return err
}

func (c cutServing) ResumeAppsStoppedForDeletion(ctx context.Context, id string) error {
	err := c.keptServing.ResumeAppsStoppedForDeletion(ctx, id)
	c.do("apps on")
	return err
}

// bareStore is dyingStore that can also be asked for read replicas, as every real store can.
type bareStore struct {
	dyingStore
	storage.ReplicaReader
}

// on puts the project on the server d.
func (b *bareLab) on(d *dyingServer) {
	b.svc.store = bareStore{dyingStore{b.store, d}, b.store}
	b.svc.SetProjectWorkloadStopper(cutServing{b.kept, d})
}

// pass is another server that looks once, a while later. Every lease of the one before went with it.
func (b *bareLab) pass(t *testing.T) {
	t.Helper()
	b.on(&dyingServer{})
	b.svc.SetOperationClaimer(newInProcessOperationClaimer())
	w := NewInterruptedWork(b.store, b.pauses, b.pauses, b.svc)
	w.now = func() time.Time { return time.Now().Add(20 * time.Second) }
	w.RunOnce(context.Background())
}

func (b *bareLab) loseServerAt(at int, opts DeprovisionOptions) {
	b.on(&dyingServer{dieAt: at})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = b.svc.ScheduleDeletion(context.Background(), bareProject, opts)
	}()
	<-done
}

// record puts the deletion on record as a lost server left it.
func (b *bareLab) record(t *testing.T) {
	t.Helper()
	at := time.Now().Add(-time.Minute).UTC()
	b.change(t, func(i *domain.DatabaseInstance) {
		i.PauseReason, i.DeletionScheduledAt, i.UpdatedAt = PauseReasonDeletion, &at, &domain.FlexTime{Time: at}
	})
}

func (b *bareLab) requireGivenBack(t *testing.T) {
	t.Helper()
	got := b.bare(t)
	if got.Status != string(domain.StatusActive) || got.PauseReason != "" || got.DeletionScheduledAt != nil || got.DeletionDeleteBackups {
		t.Fatalf("the project is %s, reason %q, recorded %v; want it as before the delete", got.Status, got.PauseReason, got.DeletionScheduledAt)
	}
	b.kept.requireBack(t)
}

func TestDeleteWithoutADatabaseCutAtAnyStep(t *testing.T) {
	whole := &dyingServer{}
	b := newBareLab(t)
	b.on(whole)
	if err := b.remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(whole.did) < 4 || whole.did[0] != "saved ACTIVE" {
		t.Fatalf("did %v, want the deletion written down before anything stops", whole.did)
	}
	for at := 1; at <= len(whole.did); at++ {
		t.Run(fmt.Sprintf("%d %s", at, whole.did[at-1]), func(t *testing.T) {
			b := newBareLab(t)
			b.loseServerAt(at, DeprovisionOptions{})
			b.pass(t)
			if got := b.bare(t); got.Status != string(domain.StatusPendingDeletion) || got.DeletionDueAt == nil {
				t.Fatalf("after a stop at %q the project is %s", whole.did[at-1], got.Status)
			}
		})
	}
}

func TestDeleteWithoutADatabaseKeepsTheBackupChoice(t *testing.T) {
	b := newBareLab(t)
	yes := true
	b.loseServerAt(2, DeprovisionOptions{DeleteBackups: &yes})
	b.pass(t)
	if got := b.bare(t); got.Status != string(domain.StatusPendingDeletion) || !got.DeletionDeleteBackups {
		t.Fatalf("the project is %s, delete backups %t; want what was asked", got.Status, got.DeletionDeleteBackups)
	}
}

func TestDeleteNotRecordedStopsNothing(t *testing.T) {
	b := newBareLab(t)
	b.svc.store = refusingStore{b.store, b.store}
	if err := b.remove(context.Background()); !errors.Is(err, errClusterCut) {
		t.Fatalf("got %v, want the failed write", err)
	}
	b.requireUntouched(t)
}

// refusingStore writes no row.
type refusingStore struct {
	storage.InstanceStore
	storage.ReplicaReader
}

func (refusingStore) UpdateIfStatus(*domain.DatabaseInstance, string) error { return errClusterCut }

func TestDeleteWithoutADatabaseStartsTheAppsAgain(t *testing.T) {
	b := newBareLab(t)
	b.kept.stopErr = errClusterCut
	if err := b.remove(context.Background()); !errors.Is(err, ErrDeletionStopFailed) || errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("got %v, want a refused deletion", err)
	}
	b.requireGivenBack(t)
}

// The give back itself is cut: the record still stands, and the deletion is finished.
func TestDeleteWithoutADatabaseCutWhileItIsGivenBack(t *testing.T) {
	b := newBareLab(t)
	b.kept.stopErr = errClusterCut
	// recorded, apps marked, apps stopped, functions on
	b.loseServerAt(4, DeprovisionOptions{})
	b.kept.stopErr = nil
	b.pass(t)
	if got := b.bare(t).Status; got != string(domain.StatusPendingDeletion) {
		t.Fatalf("the project is %s, want PENDING_DELETION", got)
	}
}

func TestARecordedDeleteWithoutADatabaseIsGivenBackByTheOtherServer(t *testing.T) {
	t.Run("apps never stop", func(t *testing.T) {
		b := newBareLab(t)
		b.record(t)
		b.kept.stopErr = errClusterCut
		b.pass(t)
		b.requireGivenBack(t)
	})
	t.Run("protected meanwhile", func(t *testing.T) {
		b := newBareLab(t)
		b.record(t)
		b.change(t, func(i *domain.DatabaseInstance) { i.DeletionProtection = boolPtr(true) })
		b.pass(t)
		if b.kept.stops != 0 {
			t.Fatalf("stopped the apps %d times of a project that is protected", b.kept.stops)
		}
		b.requireGivenBack(t)
	})
}

func TestARecordedDeleteWithoutADatabaseMarksTheAppsFirst(t *testing.T) {
	b := newBareLab(t)
	b.record(t)
	b.pass(t)
	if len(b.kept.order) < 2 || b.kept.order[0] != "mark" || b.kept.order[1] != "stop" {
		t.Fatalf("order %v, want the running apps recorded before they stop", b.kept.order)
	}
}

// The deletion of a leaving account is never given up: it is tried until the apps stop.
func TestDeleteWithoutADatabaseOfALeavingAccountGoesOn(t *testing.T) {
	b := newBareLab(t)
	b.pauses.SetAccountDeletions(leavingAccount{day: time.Now().Add(20 * 24 * time.Hour), pending: true})
	b.kept.stopErr = errClusterCut
	if err := b.remove(context.Background()); !errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("got %v, want ErrDeletionContinues", err)
	}
	if got := b.bare(t); !bareDeletionRecorded(got) || b.kept.resumed != 0 {
		t.Fatalf("recorded %t, apps started %d; want the record kept and nothing started", bareDeletionRecorded(got), b.kept.resumed)
	}
	b.kept.stopErr = nil
	b.pass(t)
	if got := b.bare(t).Status; got != string(domain.StatusPendingDeletion) {
		t.Fatalf("the project is %s, want PENDING_DELETION", got)
	}
}

func TestACancelledAccountTakesARecordedDeleteWithoutADatabaseBack(t *testing.T) {
	b := newBareLab(t)
	b.record(t)
	if err := b.svc.CancelAccountsDeletion(context.Background(), bareProject); err != nil {
		t.Fatal(err)
	}
	b.requireGivenBack(t)
}

func TestTwoDeletesWithoutADatabase(t *testing.T) {
	b := newBareLab(t)
	if err := b.remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	due, stops := *b.bare(t).DeletionDueAt, b.kept.stops
	if err := b.remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := b.bare(t); !got.DeletionDueAt.Equal(due) || b.kept.stops != stops {
		t.Fatalf("due %v then %v, stops %d then %d; want the second click to change nothing", due, got.DeletionDueAt, stops, b.kept.stops)
	}
}

func TestCancelWithoutADatabaseLeavesNoRecord(t *testing.T) {
	b := newBareLab(t)
	setOrgTier(b.svc, "org1", domain.Standard)
	if err := b.remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := b.svc.CancelDeletion(context.Background(), bareProject); err != nil {
		t.Fatal(err)
	}
	b.pass(t)
	if got := b.bare(t); got.Status != string(domain.StatusActive) || got.PauseReason != "" || got.DeletionScheduledAt != nil {
		t.Fatalf("the project is %s, reason %q, recorded %v; want it kept", got.Status, got.PauseReason, got.DeletionScheduledAt)
	}
}

func TestAddBesideADeleteWithoutADatabase(t *testing.T) {
	b := newBareLab(t)
	b.change(t, func(i *domain.DatabaseInstance) { i.DeploymentMode = domain.ModeK8s })
	b.record(t)
	if _, err := b.svc.AddDatabase(context.Background(), bareProject, addPostgres()); !errors.Is(err, storage.ErrProjectDeleting) {
		t.Fatalf("got %v, want ErrProjectDeleting", err)
	}
	if got := b.bare(t); !bareDeletionRecorded(got) {
		t.Fatalf("the refused add changed the project: %s %q", got.Status, got.PauseReason)
	}
}

// A project with a database that carries the reason of an old deletion is not taken for one being deleted.
func TestDeleteWithADatabaseIsUnchanged(t *testing.T) {
	b := newBareLab(t)
	b.record(t)
	b.addsItsDatabase(t)
	if b.bare(t).NoDatabase {
		t.Fatal("the project still has no database")
	}
	b.pass(t)
	if got := b.bare(t); got.Status != string(domain.StatusActive) || b.kept.stops != 0 {
		t.Fatalf("the project is %s, apps stopped %d times; want it left alone", got.Status, b.kept.stops)
	}
}

// The owner's switch read the project before the deletion was recorded and writes after it: the record is gone, and
// the apps must still start again.
func TestProtectionWrittenOverTheRecordStillStartsTheApps(t *testing.T) {
	b := newBareLab(t)
	before := b.bare(t).Clone()
	before.DeletionProtection = boolPtr(true)
	b.svc.SetProjectWorkloadStopper(actingStopper{b.kept, func() {
		if err := b.store.Update(before); err != nil {
			t.Error(err)
		}
	}})
	if err := b.remove(context.Background()); !errors.Is(err, ErrDeletionProtected) {
		t.Fatalf("got %v, want ErrDeletionProtected", err)
	}
	b.requireGivenBack(t)
}

// protectingRestart is the owner protecting the project while its functions start again.
type protectingRestart struct {
	*keptServing
	protect func()
}

func (p protectingRestart) RestartFunctionRuntime(ctx context.Context, id string) error {
	p.protect()
	return p.keptServing.RestartFunctionRuntime(ctx, id)
}

func TestProtectionTurnedOnWhileADeleteIsGivenBackStays(t *testing.T) {
	b := newBareLab(t)
	b.kept.stopErr = errClusterCut
	b.svc.SetProjectWorkloadStopper(protectingRestart{b.kept, func() { b.protectByAnotherServer(t) }})
	if err := b.remove(context.Background()); err == nil {
		t.Fatal("want a refused deletion")
	}
	b.requireGivenBack(t)
	if !isProtected(b.bare(t)) {
		t.Fatal("the protection the owner turned on is gone")
	}
}

// hangingStopper never ends its stop by itself.
type hangingStopper struct{ *keptServing }

func (hangingStopper) StopProjectWorkloads(ctx context.Context, _ string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestARecordedDeleteWithoutADatabaseThatHangsIsGivenBack(t *testing.T) {
	limit := recordedStopLimit
	recordedStopLimit = 20 * time.Millisecond
	t.Cleanup(func() { recordedStopLimit = limit })
	b := newBareLab(t)
	b.record(t)
	b.svc.SetProjectWorkloadStopper(hangingStopper{b.kept})
	ended := make(chan error, 1)
	go func() { ended <- b.svc.finishBareDeletion(context.Background(), bareProject) }()
	select {
	case err := <-ended:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("got %v, want the limit", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the stop holds the sweep up")
	}
	b.requireGivenBack(t)
}

// The server that finishes it is itself ended: the record stays for the next one.
func TestARecordedDeleteWithoutADatabaseOutlivesTheServerThatFinishesIt(t *testing.T) {
	b := newBareLab(t)
	b.record(t)
	ctx, end := context.WithCancel(context.Background())
	defer end()
	b.svc.SetProjectWorkloadStopper(actingStopper{b.kept, end})
	b.kept.stopErr = context.Canceled
	if err := b.svc.finishBareDeletion(ctx, bareProject); err == nil {
		t.Fatal("want the end of the server")
	}
	if !bareDeletionRecorded(b.bare(t)) || b.kept.resumed != 0 {
		t.Fatalf("recorded %t, apps started %d; want the record kept for the next server", bareDeletionRecorded(b.bare(t)), b.kept.resumed)
	}
}

// The click that comes while the deletion is given back is refused. The project then runs, says that it is not
// protected, and takes the protection at the next click.
func TestAProjectWhoseDeleteWasGivenBackTakesTheProtectionRightAfter(t *testing.T) {
	b := newBareLab(t)
	b.kept.stopErr = errClusterCut
	var refused error
	b.svc.SetProjectWorkloadStopper(protectingRestart{b.kept, func() { refused = b.svc.SetDeletionProtection(bareProject, true) }})
	if err := b.remove(context.Background()); !errors.Is(err, ErrDeletionStopFailed) {
		t.Fatalf("got %v, want a refused deletion", err)
	}
	b.requireGivenBack(t)
	if !errors.Is(refused, ErrProjectOperationRunning) || isProtected(b.bare(t)) {
		t.Fatalf("protect: %v, protected %t; want it refused and off", refused, isProtected(b.bare(t)))
	}
	if err := b.svc.SetDeletionProtection(bareProject, true); err != nil || !isProtected(b.bare(t)) {
		t.Fatalf("protect again: %v, protected %t; want it on", err, isProtected(b.bare(t)))
	}
	if err := b.remove(context.Background()); !errors.Is(err, ErrDeletionProtected) {
		t.Fatalf("delete: %v, want it refused for the protection", err)
	}
}

// A delete whose server loses the project while the apps stop says that it goes on: the record stands, and another
// server finishes it.
func TestADeleteWithoutADatabaseThatLosesItsLeaseSaysThatItGoesOn(t *testing.T) {
	b, claims := newBareLab(t), &cutClaimer{}
	b.svc.SetOperationClaimer(claims)
	b.svc.SetProjectWorkloadStopper(actingStopper{b.kept, func() { claims.outages++ }})
	err := b.remove(context.Background())
	if !errors.Is(err, ErrDeletionStopFailed) || !errors.Is(err, ErrDeletionContinues) || !errors.Is(err, errLeaseLost) {
		t.Fatalf("got %v, want it to say that the deletion goes on", err)
	}
	if row := b.bare(t); !bareDeletionRecorded(row) || b.kept.resumed != 0 {
		t.Fatalf("status %s, reason %q, apps started %d; want the record to stand", row.Status, row.PauseReason, b.kept.resumed)
	}
	b.svc.SetProjectWorkloadStopper(b.kept)
	if err := b.svc.finishBareDeletion(context.Background(), bareProject); err != nil {
		t.Fatal(err)
	}
	if row := b.bare(t); row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("status %s, want PENDING_DELETION", row.Status)
	}
}

// answerLost does the write with that number and says that it failed.
type answerLost struct {
	bareStore
	at int
}

func (s *answerLost) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	err := s.bareStore.UpdateIfStatus(inst, expected)
	if s.at--; s.at == 0 && err == nil {
		return errors.New("the connection was lost before the answer")
	}
	return err
}

// The record or the schedule was written and only its answer lost. A deletion that stands never says that nothing
// happened: an account's deletion would take the project off its list, and a cancel would not bring it back.
func TestADeleteWithoutADatabaseWhoseAnswerIsLostIsToldAsGoingOn(t *testing.T) {
	for name, tc := range map[string]struct {
		at   int
		want domain.ProvisioningStage
	}{
		"of the record":   {1, domain.StatusActive},
		"of the schedule": {2, domain.StatusPendingDeletion},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBareLab(t)
			b.pauses.SetAccountDeletions(leavingAccount{day: time.Now().Add(20 * 24 * time.Hour), pending: true})
			b.svc.store = &answerLost{bareStore{dyingStore{b.store, &dyingServer{}}, b.store}, tc.at}
			err := b.remove(context.Background())
			row := b.bare(t)
			if row.Status != string(tc.want) || row.DeletionScheduledAt == nil {
				t.Fatalf("status %s, asked for at %v; want the write done", row.Status, row.DeletionScheduledAt)
			}
			if !errors.Is(err, ErrDeletionStopFailed) || !errors.Is(err, ErrDeletionContinues) {
				t.Fatalf("got %v, want it to say that the deletion goes on", err)
			}
		})
	}
}
