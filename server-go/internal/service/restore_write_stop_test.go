package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1219: data written between the safety backup and the replace must be in
// what a rollback brings back, and writes must come back on every path.

var errInjectedStop = errors.New("injected")

func stopRowOf(t *testing.T, w *inPlaceWorld) *domain.DatabaseInstance {
	t.Helper()
	row, err := w.instances.FindByProjectID("proj-a")
	if err != nil || row == nil {
		t.Fatalf("read the project: %v", err)
	}
	return row
}

func assertWritesBack(t *testing.T, w *inPlaceWorld) {
	t.Helper()
	if w.stopped {
		t.Errorf("writes are still stopped: %v", w.calls)
	}
	if writesStoppedOn(stopRowOf(t, w)) {
		t.Errorf("the project still says its writes are stopped: %s", stopRowOf(t, w).RollbackLog)
	}
}

func TestWriteStop_ARollbackBringsBackWhatWasWrittenUntilTheStop(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errInjectedStop}
	ctx, phases := phasesOf(context.Background())

	err := restorer.Restore(ctx, w, "proj-a", restoreAt())

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || !strings.Contains(outcome.Public, "when writes were stopped") {
		t.Fatalf("answer = %v", err)
	}
	if len(w.targets) != 2 || w.targets[1]["backupID"] != "safety-1" {
		t.Fatalf("the rollback must recover the safety backup, got %v", w.targets)
	}
	if !slices.Contains(*phases, domain.RestoreStepStoppingWrites) {
		t.Errorf("the customer is not told: %v", *phases)
	}
	assertWritesBack(t, w)
}

func TestWriteStop_NothingIsReplacedWhenWritesCannotBeHeld(t *testing.T) {
	for name, arrange := range map[string]func(*inPlaceWorld){
		"stopping fails":         func(w *inPlaceWorld) { w.stopErr = errInjectedStop },
		"the safety copy fails":  func(w *inPlaceWorld) { w.backupErr = errInjectedStop },
		"the copy does not read": func(w *inPlaceWorld) { w.safetyTargetErr = errInjectedStop },
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, inPlaceProject())
			arrange(w)

			err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

			var outcome *InPlaceRestoreError
			if !errors.As(err, &outcome) || !strings.Contains(outcome.Public, "nothing was changed") &&
				!strings.Contains(outcome.Public, "Nothing was changed") {
				t.Fatalf("answer = %v", err)
			}
			if slices.Contains(w.calls, "replace") {
				t.Fatalf("replaced: %v", w.calls)
			}
			if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) {
				t.Errorf("status = %s", row.Status)
			}
			assertWritesBack(t, w)
		})
	}
}

func TestWriteStop_AStopThatCannotBeUndoneAfterAFailedCopyIsSaid(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.backupErr, w.resumeErrs = errInjectedStop, []error{errInjectedStop}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	if err == nil || !strings.Contains(err.Error(), RestoreWritesStillStopped) {
		t.Fatalf("answer = %v", err)
	}
	if row := stopRowOf(t, w); row.Status == string(domain.StatusActive) {
		t.Errorf("status = %s over a database that refuses writes", row.Status)
	}
}

func TestWriteStop_AnUntouchedDatabaseTakesWritesAgain(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{notReplaced(errInjectedStop)}

	_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	assertWritesBack(t, w)
	if at, active := slices.Index(w.calls, "resume-writes"), slices.Index(w.calls, "observed:ACTIVE"); at < 0 || at > active {
		t.Errorf("writes come back before the project reads running: %v", w.calls)
	}
}

func TestWriteStop_TheStopIsOnRecordBeforeItIsMade(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	recorded := false
	w.onStop = func(context.Context) { recorded = writesStoppedOn(stopRowOf(t, w)) }

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !recorded {
		t.Error("writes were stopped before the project said so")
	}
	assertWritesBack(t, w)
}

func TestWriteStop_TheStopHasATimeLimit(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	limits := []time.Duration{}
	note := func(ctx context.Context) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Error("writes may stay stopped for as long as a step hangs")
			return
		}
		limits = append(limits, time.Until(deadline))
	}
	w.onStop = note

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(limits) != 1 || limits[0] > writeStopLimit {
		t.Errorf("limits = %v", limits)
	}
}

func TestWriteStop_AStoppedProjectIsNotHeld(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	w, restorer := newInPlaceWorld(t, project)

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if slices.Contains(w.calls, "stop-writes") {
		t.Errorf("nothing is ever put back for a stopped project: %v", w.calls)
	}
}

func recoveryOf(w *inPlaceWorld, claimer ProjectOperationClaimer) *ProvisioningService {
	s := NewProvisioningService(w.instances, nil, nil)
	s.SetRestoreWriteResumer(w.ResumeWrites)
	if claimer != nil {
		s.SetOperationClaimer(claimer)
	}
	return s
}

func TestWriteStop_AReleaseThatFailsIsTriedAgainByTheRecoveryPass(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{notReplaced(errInjectedStop)}
	w.resumeErrs = []error{errInjectedStop, errInjectedStop}

	_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	if !w.stopped || !writesStoppedOn(stopRowOf(t, w)) {
		t.Fatalf("a release that failed must stay on record: %v %s", w.calls, stopRowOf(t, w).RollbackLog)
	}
	recovery := recoveryOf(w, nil)
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	if !w.stopped {
		t.Fatal("the second failure was taken for success")
	}
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	assertWritesBack(t, w)
}

// The process died with writes stopped: the row reads replacing and nobody holds it.
func deadWithWritesStopped(t *testing.T) *inPlaceWorld {
	t.Helper()
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepReplacing
	log, err := withWritesStopped(project.RollbackLog, "dead-run")
	if err != nil {
		t.Fatal(err)
	}
	project.RollbackLog = log
	w, _ := newInPlaceWorld(t, project)
	w.stopped = true
	return w
}

func TestWriteStop_WritesComeBackAfterTheProcessDied(t *testing.T) {
	w := deadWithWritesStopped(t)

	recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())

	assertWritesBack(t, w)
	if row := stopRowOf(t, w); row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Errorf("step = %s", row.CurrentStep)
	}
}

func TestWriteStop_ARunningRestoreKeepsItsStop(t *testing.T) {
	w := deadWithWritesStopped(t)
	claimer := NewInProcessOperationClaimer()
	release, claimed, err := claimer.Claim(context.Background(), "proj-a", OperationRestore)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	defer release()

	recoveryOf(w, claimer).RecoverInterruptedInPlaceRestores(context.Background())

	if !w.stopped {
		t.Error("the stop of a restore that is still running was lifted")
	}
}

func TestWriteStop_ASecondTryHoldsAndReleasesAgain(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errInjectedStop}
	_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	w.calls = nil

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("second try: %v", err)
	}
	if !slices.Contains(w.calls, "stop-writes") {
		t.Errorf("calls = %v", w.calls)
	}
	assertWritesBack(t, w)
}

func TestWriteStop_TheRecordKeepsOtherNotes(t *testing.T) {
	log, err := withWritesStopped(`[{"name":"other","ok":false}]`, "a-run")
	if err != nil || !strings.Contains(log, "other") {
		t.Fatalf("log = %s, %v", log, err)
	}
	cleared, err := withWritesStopped(log, "")
	if err != nil || !strings.Contains(cleared, "other") || writesStoppedOn(&domain.DatabaseInstance{RollbackLog: cleared}) {
		t.Fatalf("cleared = %s, %v", cleared, err)
	}
}
