package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1171: an in-place restore whose closing status write fails, or whose
// process stops, must not leave the project RESTORING with no way out.

var errWriteLost = errors.New("platform database unreachable")

// flakyStatusStore fails the status writes a test picks.
type flakyStatusStore struct {
	storage.InstanceStore
	fails    func(*domain.DatabaseInstance) bool
	left     int  // how many matching writes fail
	lands    bool // the failed write is stored all the same: only its answer is lost
	attempts int
}

func (s *flakyStatusStore) write(inst *domain.DatabaseInstance, store func() error) error {
	if !s.fails(inst) {
		return store()
	}
	s.attempts++
	if s.left == 0 {
		return store()
	}
	s.left--
	if s.lands {
		if err := store(); err != nil {
			return err
		}
	}
	return errWriteLost
}

func (s *flakyStatusStore) Update(inst *domain.DatabaseInstance) error {
	return s.write(inst, func() error { return s.InstanceStore.Update(inst) })
}

func (s *flakyStatusStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	return s.write(inst, func() error { return s.InstanceStore.UpdateIfStatus(inst, expected) })
}

func (s *flakyStatusStore) UpdateRestoreRun(inst *domain.DatabaseInstance, step, rollbackLog string) error {
	return s.write(inst, func() error { return s.InstanceStore.UpdateRestoreRun(inst, step, rollbackLog) })
}

func activeWrite(i *domain.DatabaseInstance) bool { return i.Status == string(domain.StatusActive) }
func stoppedWrite(i *domain.DatabaseInstance) bool {
	return i.CurrentStep == domain.RestoreStepRestoreStopped
}
func replacingWrite(i *domain.DatabaseInstance) bool {
	return i.CurrentStep == domain.RestoreStepReplacing
}

const everyTime = 1000

func flakyRestore(t *testing.T, store *flakyStatusStore) (*inPlaceWorld, *InPlaceRestore) {
	t.Helper()
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	store.InstanceStore = w.instances
	restorer.instances = store
	restorer.after = immediately
	return w, restorer
}

// immediately is a wait that is already over.
func immediately(time.Duration) <-chan time.Time {
	ready := make(chan time.Time, 1)
	ready <- time.Time{}
	return ready
}

func storedRow(t *testing.T, store storage.InstanceStore) *domain.DatabaseInstance {
	t.Helper()
	row, err := store.FindByProjectID("proj-a")
	if err != nil || row == nil {
		t.Fatalf("read the project: %v", err)
	}
	return row
}

// onePass runs the recovery pass the server runs, once, as a new process would.
func onePass(store storage.InstanceStore, claimer ProjectOperationClaimer) {
	svc := NewProvisioningService(store, nil, k8s.NewMockClient())
	if claimer != nil {
		svc.SetOperationClaimer(claimer)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.RunCreateRecovery(ctx, time.Hour)
}

func TestInPlaceRestore_AFailedFinalWriteIsTriedAgain(t *testing.T) {
	store := &flakyStatusStore{fails: activeWrite, left: 3}
	w, restorer := flakyRestore(t, store)

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("restore: %v", err)
	}
	row := storedRow(t, w.instances)
	if row.Status != string(domain.StatusActive) || row.CurrentStep != "" {
		t.Fatalf("project is %s/%s, want ACTIVE", row.Status, row.CurrentStep)
	}
	if !hasEntry(w.calls, "observed:ACTIVE") {
		t.Fatalf("the pools were not told: %v", w.calls)
	}
}

func TestInPlaceRestore_AFinalWriteWhoseAnswerIsLostIsASuccess(t *testing.T) {
	store := &flakyStatusStore{fails: activeWrite, left: 1, lands: true}
	w, restorer := flakyRestore(t, store)

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if !hasEntry(w.calls, "observed:ACTIVE") {
		t.Fatalf("the pools were not told: %v", w.calls)
	}
}

func TestInPlaceRestore_WritesThatKeepFailingEndAsStoppedByTheRecoveryPass(t *testing.T) {
	store := &flakyStatusStore{fails: activeWrite, left: everyTime}
	w, restorer := flakyRestore(t, store)

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	if !errors.Is(err, errWriteLost) {
		t.Fatalf("err = %v, want the lost write", err)
	}
	if !w.released {
		t.Fatal("the lease was kept")
	}
	if store.attempts < 2 || store.attempts > 10 {
		t.Fatalf("%d attempts, want a bounded retry", store.attempts)
	}

	onePass(w.instances, nil)

	row := storedRow(t, w.instances)
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Fatalf("project is %s/%s, want stopped and restorable", row.Status, row.CurrentStep)
	}
	// The copy taken before the replace stays named.
	if !strings.Contains(row.FailureReason, "safety-1") {
		t.Fatalf("reason = %q", row.FailureReason)
	}
}

func TestRecovery_AReplaceWhoseProcessStoppedEndsAsStopped(t *testing.T) {
	stuck := inPlaceProject()
	stuck.Status, stuck.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepReplacing
	w, _ := newInPlaceWorld(t, stuck)

	onePass(w.instances, nil)

	row := storedRow(t, w.instances)
	if row.CurrentStep != domain.RestoreStepRestoreStopped || row.FailureReason != InPlaceInterruptedReason {
		t.Fatalf("project is %s/%s %q", row.Status, row.CurrentStep, row.FailureReason)
	}
	if row.Status != string(domain.StatusRestoring) {
		t.Fatalf("project is %s: nothing proved its database", row.Status)
	}
}

func TestRecovery_ARestoreThatHoldsItsProjectIsLeftAlone(t *testing.T) {
	running := inPlaceProject()
	running.Status, running.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepReplacing
	w, _ := newInPlaceWorld(t, running)
	claimer := NewInProcessOperationClaimer()
	release, claimed, err := claimer.Claim(context.Background(), "proj-a", OperationRestore)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}

	onePass(w.instances, claimer)
	if row := storedRow(t, w.instances); row.CurrentStep != domain.RestoreStepReplacing {
		t.Fatalf("a running restore was marked %s", row.CurrentStep)
	}

	release()
	onePass(w.instances, claimer)
	if row := storedRow(t, w.instances); row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Fatalf("after the release it is still %s", row.CurrentStep)
	}
}

func TestRecovery_ACopyBeingBuiltIsLeftAlone(t *testing.T) {
	copyTarget := inPlaceProject()
	copyTarget.Status, copyTarget.RestoredFromProjectID = string(domain.StatusRestoring), "proj-src"
	w, _ := newInPlaceWorld(t, copyTarget)

	onePass(w.instances, nil)

	if row := storedRow(t, w.instances); row.CurrentStep != "" || row.FailureReason != "" {
		t.Fatalf("a copy was marked %s %q", row.CurrentStep, row.FailureReason)
	}
}

func TestInPlaceRestore_ARolledBackProjectSurvivesAFailedWrite(t *testing.T) {
	store := &flakyStatusStore{fails: activeWrite, left: 2}
	w, restorer := flakyRestore(t, store)
	w.replaceErrs = []error{errors.New("recovery failed")}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) {
		t.Fatalf("err = %v, want the put-back outcome", err)
	}
	if row := storedRow(t, w.instances); row.Status != string(domain.StatusActive) {
		t.Fatalf("project is %s", row.Status)
	}
}

func TestInPlaceRestore_AnUnchangedProjectSurvivesAFailedWrite(t *testing.T) {
	store := &flakyStatusStore{fails: activeWrite, left: 2}
	w, restorer := flakyRestore(t, store)
	w.replaceErrs = []error{ErrDatabaseNotReplaced}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) {
		t.Fatalf("err = %v, want the nothing-changed outcome", err)
	}
	if row := storedRow(t, w.instances); row.Status != string(domain.StatusActive) {
		t.Fatalf("project is %s", row.Status)
	}
}

func TestInPlaceRestore_TheWayBackIsStillNamedAfterAFailedWrite(t *testing.T) {
	store := &flakyStatusStore{fails: stoppedWrite, left: 2}
	w, restorer := flakyRestore(t, store)
	w.replaceErrs = []error{errors.New("recovery failed"), errors.New("rollback failed")}

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err == nil {
		t.Fatal("want the failure")
	}
	row := storedRow(t, w.instances)
	if row.CurrentStep != domain.RestoreStepRestoreStopped || row.FailureReason == "" {
		t.Fatalf("project is %s/%s %q", row.Status, row.CurrentStep, row.FailureReason)
	}
}

// The first write can land with only its answer lost: nothing has been touched.
func TestInPlaceRestore_ALostFirstWriteReturnsAnUntouchedProjectToService(t *testing.T) {
	store := &flakyStatusStore{fails: replacingWrite, left: 1, lands: true}
	w, restorer := flakyRestore(t, store)

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err == nil {
		t.Fatal("want the failure")
	}
	if hasEntry(w.calls, "replace") {
		t.Fatal("the database was replaced")
	}
	if !hasEntry(w.calls, "probe") {
		t.Fatal("turned ACTIVE without a probe")
	}
	if row := storedRow(t, w.instances); row.Status != string(domain.StatusActive) {
		t.Fatalf("project is %s/%s", row.Status, row.CurrentStep)
	}
}

func TestInPlaceRestore_ALostFirstWriteWithNoAnswerFromTheDatabaseStaysOut(t *testing.T) {
	store := &flakyStatusStore{fails: replacingWrite, left: 1, lands: true}
	w, restorer := flakyRestore(t, store)
	w.probeErrs = []error{errors.New("connection refused")}

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err == nil {
		t.Fatal("want the failure")
	}
	if row := storedRow(t, w.instances); row.Status != string(domain.StatusRestoring) {
		t.Fatalf("project is %s without proof", row.Status)
	}
}

// A project something else has moved is not written over, nor asked again.
func TestInPlaceRestore_AProjectMovedElsewhereIsNotTurnedActive(t *testing.T) {
	store := &flakyStatusStore{fails: activeWrite}
	w, restorer := flakyRestore(t, store)
	restorer.probe = probeHook(func() error {
		row := storedRow(t, w.instances)
		row.Status = string(domain.StatusDeleting)
		return w.instances.Update(row)
	})

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err == nil {
		t.Fatal("want the refusal")
	}
	if row := storedRow(t, w.instances); row.Status != string(domain.StatusDeleting) {
		t.Fatalf("project is %s", row.Status)
	}
	if store.attempts > 0 {
		t.Fatalf("%d writes over a project that moved", store.attempts)
	}
}

type probeHook func() error

func (f probeHook) Probe(context.Context, string) error { return f() }

// movedUnderWrite moves the project between the read and the closing write.
type movedUnderWrite struct{ storage.InstanceStore }

func (s movedUnderWrite) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	row, err := s.FindByProjectID(inst.ProjectID)
	if err != nil {
		return err
	}
	row.Status = string(domain.StatusPaused)
	if err := s.Update(row); err != nil {
		return err
	}
	return s.InstanceStore.UpdateIfStatus(inst, expected)
}

func TestInPlaceRestore_TheClosingWriteNeverOverwritesAProjectThatJustMoved(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	restorer.instances = movedUnderWrite{w.instances}

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("err = %v", err)
	}
	if row := storedRow(t, w.instances); row.Status != string(domain.StatusPaused) {
		t.Fatalf("project is %s", row.Status)
	}
}
