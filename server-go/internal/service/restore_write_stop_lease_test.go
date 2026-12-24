package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1219: the lease is a session lock in the platform database and can drop
// under a running restore. Another copy then opens the database, and the run
// that lost the lease must not replace it.

// lostLease is another server copy's recovery pass, run while this one still
// believes it holds the project.
func lostLease(w *inPlaceWorld) func() {
	return func() { recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background()) }
}

func TestWriteStop_ARunThatLostItsLeaseReplacesNothing(t *testing.T) {
	for name, arrange := range map[string]func(*inPlaceWorld){
		"during the safety copy":  func(w *inPlaceWorld) { w.onBackup = lostLease(w) },
		"just before the replace": func(w *inPlaceWorld) { w.onStopReplication = lostLease(w) },
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, inPlaceProject())
			arrange(w)

			err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

			if err == nil || slices.Contains(w.calls, "replace") {
				t.Fatalf("replaced a database that had been opened again: %v %v", err, w.calls)
			}
			assertWritesBack(t, w)
		})
	}
}

func TestWriteStop_ARunThatLostItsLeaseDoesNotOpenAnotherRunsDatabase(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.onBackup = func() {
		// Another run has closed the database meanwhile.
		row := stopRowOf(t, w)
		log, err := withWritesStopped(row.RollbackLog, "another-run")
		if err != nil {
			t.Fatal(err)
		}
		row.RollbackLog = log
		if err := w.instances.Update(row); err != nil {
			t.Fatal(err)
		}
	}

	_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	if !w.stopped || slices.Contains(w.calls, "replace") || !writesStoppedOn(stopRowOf(t, w)) {
		t.Errorf("another run's closed database was touched: %v", w.calls)
	}
}

// The server died while closing and the database does not answer: the
// customer must be able to restore, which needs a stopped project.
func TestWriteStop_AnUnopenableDatabaseLeavesAProjectThatCanBeRestored(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepStoppingWrites
	log, err := withWritesStopped("", "dead-run")
	if err != nil {
		t.Fatal(err)
	}
	project.RollbackLog = log
	w, _ := newInPlaceWorld(t, project)
	w.stopped, w.resumeErrs = true, []error{errInjectedStop}

	recovery := recoveryOf(w, nil)
	recovery.RecoverInterruptedInPlaceRestores(context.Background())

	row := stopRowOf(t, w)
	if row.CurrentStep != domain.RestoreStepRestoreStopped || row.FailureReason != RestoreWritesStillStopped {
		t.Fatalf("row = %s %s %q", row.Status, row.CurrentStep, row.FailureReason)
	}
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	assertWritesBack(t, w)
	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) {
		t.Errorf("status = %s", row.Status)
	}
}

// A database that was never closed is not said to be closed.
func TestWriteStop_NothingClosedIsNotAStoppedProject(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.stopErr, w.resumeErrs = errors.Join(ErrNothingClosed, errInjectedStop), []error{errInjectedStop}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || outcome.Public != RestoreNotStarted {
		t.Fatalf("answer = %v", err)
	}
	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || writesStoppedOn(row) {
		t.Errorf("row = %s %q", row.Status, row.RollbackLog)
	}
}

// The database has already been replaced when the way back finds the row is no
// longer this run's: the answer must not say nothing was changed.
func TestWriteStop_ARunLostAfterTheReplaceSaysWhatIsTrue(t *testing.T) {
	for name, arrange := range map[string]func(*inPlaceWorld){
		"before the way back": func(w *inPlaceWorld) {
			w.replaceErrs = []error{errInjectedStop}
			calls := 0
			w.onStopReplication = func() {
				if calls++; calls == 2 {
					lostLease(w)()
				}
			}
		},
		"before the project is marked running": func(w *inPlaceWorld) { w.onRestartReplication = lostLease(w) },
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, inPlaceProject())
			arrange(w)

			err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

			var outcome *InPlaceRestoreError
			if !errors.As(err, &outcome) || outcome.Public != fmt.Sprintf(RestoreUnfinishedFormat, "safety-1") {
				t.Fatalf("answer = %v", err)
			}
			if row := stopRowOf(t, w); row.Status == string(domain.StatusActive) {
				t.Errorf("a run that lost the project marked it running: %q", row.FailureReason)
			}
		})
	}
}
