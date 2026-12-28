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
	return func() {
		w.loseLease()
		recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())
	}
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

// A switchover of the platform database drops the lease of a restore that then
// goes on to pass its check: a good restore must not end as stopped.
func interruptedAtTheEnd(t *testing.T, then func(*inPlaceWorld)) (*inPlaceWorld, error) {
	t.Helper()
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.onRestartReplication = func() {
		lostLease(w)()
		if row := stopRowOf(t, w); row.CurrentStep != domain.RestoreStepRestoreStopped {
			t.Fatalf("recovery left the row at %s", row.CurrentStep)
		}
		then(w)
	}
	return w, restorer.Restore(context.Background(), w, "proj-a", restoreAt())
}

func TestWriteStop_ARestoreInterruptedByTheRecoveryPassStillEndsActive(t *testing.T) {
	w, err := interruptedAtTheEnd(t, func(*inPlaceWorld) {})

	if row := stopRowOf(t, w); err != nil || row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Fatalf("%v: %s %s %q", err, row.Status, row.CurrentStep, row.FailureReason)
	}
}

func TestWriteStop_ARowSomeoneElseTouchedIsLeftAlone(t *testing.T) {
	rewrite := func(change func(*domain.DatabaseInstance)) func(*inPlaceWorld) {
		return func(w *inPlaceWorld) {
			row := stopRowOf(t, w)
			change(row)
			if err := w.instances.Update(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	// What a second restore writes once it has its own copy.
	second := rewrite(func(row *domain.DatabaseInstance) {
		row.CurrentStep = domain.RestoreStepReplacing
		row.FailureReason += fmt.Sprintf(RestoreAlsoCopiedFormat, "safety-2")
	})
	for name, then := range map[string]func(*inPlaceWorld){
		"a second restore holds the project": func(w *inPlaceWorld) { w.leaseHeld = true },
		"a second restore is replacing":      func(w *inPlaceWorld) { w.leaseHeld = true; second(w) },
		// One that found no database takes no copy and keeps the sentence.
		"a second restore is replacing without a copy": func(w *inPlaceWorld) {
			w.leaseHeld = true
			rewrite(func(row *domain.DatabaseInstance) { row.CurrentStep = domain.RestoreStepReplacing })(w)
		},
		"a second restore came and went": rewrite(func(row *domain.DatabaseInstance) { row.FailureReason += " also safety-2" }),
		"deleted":                        rewrite(func(row *domain.DatabaseInstance) { row.Status = string(domain.StatusDeleting) }),
		"paused":                         rewrite(func(row *domain.DatabaseInstance) { row.Status = string(domain.StatusPaused) }),
	} {
		t.Run(name, func(t *testing.T) {
			var left domain.DatabaseInstance
			w, err := interruptedAtTheEnd(t, func(w *inPlaceWorld) {
				then(w)
				left = *stopRowOf(t, w)
			})

			row := stopRowOf(t, w)
			if err == nil || row.Status != left.Status || row.CurrentStep != left.CurrentStep || row.FailureReason != left.FailureReason {
				t.Fatalf("%v: %s %s %q, was %s %s %q", err, row.Status, row.CurrentStep, row.FailureReason,
					left.Status, left.CurrentStep, left.FailureReason)
			}
		})
	}
}

// The server died during the safety copy and the database does not answer.
// Whichever of the two passes comes first, the customer reads that nothing was
// changed, and the project returns by itself once the database answers.
func TestWriteStop_TheSweeperAndTheRecoveryPassAgreeInEitherOrder(t *testing.T) {
	for _, order := range []string{"sweeper first", "recovery first"} {
		t.Run(order, func(t *testing.T) { silentThenAnswering(t, order == "sweeper first") })
	}
}

func silentThenAnswering(t *testing.T, sweeperFirst bool) {
	t.Helper()
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepStoppingWrites
	log, err := withWritesStopped("", "dead-run")
	if err != nil {
		t.Fatal(err)
	}
	project.RollbackLog = log
	w, _ := newInPlaceWorld(t, project)
	w.stopped, w.resumeErrs = true, []error{errInjectedStop}
	orch := NewRestoreOrchestrator(RestoreOrchestratorConfig{Instances: w.instances})
	recovery := recoveryOf(w, nil)
	recoveryPass := func() { recovery.RecoverInterruptedInPlaceRestores(context.Background()) }
	passes := []func(){recoveryPass, func() {
		orch.markTargetInterrupted(domain.RestoreJob{ID: "j", NewProjectID: "proj-a", Mode: domain.RestoreModeInPlace})
	}}
	if sweeperFirst {
		slices.Reverse(passes)
	}
	// The database does not answer yet.
	for _, pass := range passes {
		pass()
	}
	if row := stopRowOf(t, w); row.FailureReason != RestoreWritesStillStopped || !w.stopped {
		t.Fatalf("while silent: %s %q", row.CurrentStep, row.FailureReason)
	}

	recoveryPass()

	assertWritesBack(t, w)
	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Errorf("after the database answered: %s %s %q", row.Status, row.CurrentStep, row.FailureReason)
	}
}
