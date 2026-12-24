package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1286: a stopped project's database may still take writes. It is closed
// before it is copied, so that no row lands between the copy and the replace.

func restoreStopped(w *inPlaceWorld, restorer *InPlaceRestore) error {
	return restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{original}}, "proj-a", restoreAt())
}

func requireOpenAndUnrecorded(t *testing.T, w *inPlaceWorld) {
	t.Helper()
	if row := stopRowOf(t, w); w.stopped || writesStoppedOn(row) {
		t.Errorf("closed %v, record %q", w.stopped, row.RollbackLog)
	}
}

func TestStoppedProjectIsClosedBeforeItsCopyAndOpenAfterwards(t *testing.T) {
	w, restorer := newInPlaceWorld(t, stoppedProject())
	var closedAtCopy, closedAtReplace bool
	w.onBackup = func() { closedAtCopy = w.stopped && writesStoppedOn(stopRowOf(t, w)) }
	w.onStopReplication = func() { closedAtReplace = w.stopped }

	if err := restoreStopped(w, restorer); err != nil {
		t.Fatalf("Restore = %v", err)
	}

	if !closedAtCopy || !closedAtReplace {
		t.Errorf("closed at the copy %v, at the replace %v", closedAtCopy, closedAtReplace)
	}
	requireOpenAndUnrecorded(t, w)
}

// Every end that leaves the database there lets writes in again.
func TestStoppedProjectIsOpenedAgainWhenTheRestoreDoesNotReplaceIt(t *testing.T) {
	for name, arrange := range map[string]func(*inPlaceWorld){
		"the copy failed":      func(w *inPlaceWorld) { w.backupErr = errInjectedStop },
		"the copy is unusable": func(w *inPlaceWorld) { w.safetyTargetErr = errInjectedStop },
		"nothing was swapped":  func(w *inPlaceWorld) { w.replaceErrs = []error{notReplaced(errInjectedStop)} },
		"the replace failed":   func(w *inPlaceWorld) { w.replaceErrs = []error{errInjectedStop} },
		"the check failed":     func(w *inPlaceWorld) { w.probeErrs = []error{errInjectedStop} },
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, stoppedProject())
			arrange(w)

			if err := restoreStopped(w, restorer); err == nil {
				t.Fatal("the restore should have failed")
			}

			if !slices.Contains(w.calls, "stop-writes") {
				t.Errorf("never closed: %v", w.calls)
			}
			requireOpenAndUnrecorded(t, w)
			if row := stopRowOf(t, w); row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
				t.Errorf("row = %s %s", row.Status, row.CurrentStep)
			}
		})
	}
}

// A database that runs and cannot be closed is not copied or replaced. Every
// further try meets the same, so staff are told.
func TestStoppedProjectThatCannotBeClosedIsLeftAlone(t *testing.T) {
	w, restorer := newInPlaceWorld(t, stoppedProject())
	told := &alerts{}
	restorer.alerter = told
	w.stopErr = errInjectedStop

	err := restoreStopped(w, restorer)

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || !strings.HasPrefix(outcome.Public, RestoreUncopied) {
		t.Fatalf("answer = %v", err)
	}
	if len(told.uncopiable) != 1 {
		t.Errorf("staff told %v", told.uncopiable)
	}
	if restoreSteps(w, "safety-backup") != 0 || restoreSteps(w, "replace") != 0 {
		t.Errorf("calls %v", w.calls)
	}
	requireOpenAndUnrecorded(t, w)
}

// requireNamedAndUnrecorded wants no stop record left, and a copy that was
// made named, or the customer never learns of it.
func requireNamedAndUnrecorded(t *testing.T, row *domain.DatabaseInstance, copied bool) {
	t.Helper()
	want := 0
	if copied {
		want = 1
	}
	if saved := SavedCopies(row.RollbackLog); len(saved) != want {
		t.Errorf("saved copies %v, want %d", saved, want)
	}
	if writesStoppedOn(row) {
		t.Errorf("record stays: %q", row.RollbackLog)
	}
}

// Nothing answered the close: the copy settles it. One that works proves the
// database was running and open, so nothing is replaced.
func TestStoppedProjectThatDidNotAnswerTheCloseIsNotReplacedOpen(t *testing.T) {
	for name, copyErr := range map[string]error{"the copy works": nil, "the copy fails": errInjectedStop} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, stoppedProject())
			w.stopErr, w.backupErr = errors.Join(ErrNothingClosed, errInjectedStop), copyErr

			if err := restoreStopped(w, restorer); err == nil {
				t.Fatal("the restore should have failed")
			}

			if restoreSteps(w, "safety-backup") != 1 || restoreSteps(w, "replace") != 0 {
				t.Errorf("calls %v", w.calls)
			}
			requireNamedAndUnrecorded(t, stopRowOf(t, w), copyErr == nil)
		})
	}
}

// A database that is gone has nothing to close.
func TestStoppedProjectWithoutADatabaseIsRestoredWithoutClosing(t *testing.T) {
	w, restorer := newInPlaceWorld(t, stoppedProject())
	w.stopErr = errInjectedStop

	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{{}}}, "proj-a", restoreAt())

	if err != nil || slices.Contains(w.calls, "stop-writes") {
		t.Errorf("Restore = %v, calls %v", err, w.calls)
	}
}

// The recovery pass opened the database under a run that lost its lease: rows
// may have landed since the copy, so nothing is replaced.
func TestStoppedProjectOpenedByThePassDuringTheCopyIsNotReplaced(t *testing.T) {
	w, restorer := newInPlaceWorld(t, stoppedProject())
	w.onBackup = func() { recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background()) }

	err := restoreStopped(w, restorer)

	if err == nil || restoreSteps(w, "replace") != 0 || w.stopped {
		t.Errorf("Restore = %v, calls %v, closed %v", err, w.calls, w.stopped)
	}
}

// Every engine's adapter is asked to close a stopped project's database before
// it is asked for the copy.
func TestEveryEngineClosesAStoppedProjectBeforeItsCopy(t *testing.T) {
	for kind, build := range cutKinds() {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			row := r.row(t)
			row.Status, row.CurrentStep, row.FailureReason = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped, RestoreStoppedReason
			if err := r.world.instances.Update(row); err != nil {
				t.Fatal(err)
			}
			watch := &closeWatch{InPlaceCluster: r.cluster}
			r.cluster = watch

			_ = r.run()

			if want := []string{"close", "copy"}; len(watch.calls) < 2 || !slices.Equal(watch.calls[:2], want) {
				t.Errorf("calls = %v", watch.calls)
			}
		})
	}
}

// closeWatch records the order an adapter is asked to close and to copy.
type closeWatch struct {
	InPlaceCluster
	calls []string
}

func (w *closeWatch) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	w.calls = append(w.calls, "close")
	return w.InPlaceCluster.StopWrites(ctx, inst)
}

func (w *closeWatch) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	w.calls = append(w.calls, "copy")
	return w.InPlaceCluster.TakeSafetyBackup(ctx, inst)
}

func (w *closeWatch) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	return w.InPlaceCluster.(DatabaseIdentifier).DatabaseIdentity(ctx, inst)
}

// A record an earlier run left is how the pass knows to return the project to
// service: a retry that could not ask the database leaves it there.
func TestStoppedProjectAClosedOneKeepsItsRecordWhenNothingAnswers(t *testing.T) {
	project := stoppedProject()
	project.FailureReason = RestoreWritesStillStopped
	log, err := withWritesStopped("", "dead-run")
	if err != nil {
		t.Fatal(err)
	}
	project.RollbackLog = log
	w, restorer := newInPlaceWorld(t, project)
	w.stopped, w.backupErr = true, errInjectedStop
	w.stopErr = errors.Join(ErrNothingClosed, errInjectedStop)

	_ = restoreStopped(w, restorer)
	recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())

	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || writesStoppedOn(row) || w.stopped {
		t.Errorf("row = %s %q, closed %v", row.Status, row.FailureReason, w.stopped)
	}
}
