package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1228: what a stopped project reads and keeps when a restore is refused
// or rebuilds its database.

// A second try that is refused after its own copy answers with every copy the
// project page names.
func TestInPlaceRestore_ARefusedSecondTryNamesTheCopiesThePageNames(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	project.FailureReason = "this restore has not succeeded; the data from just before it is in backup older-1"
	w, restorer := newInPlaceWorld(t, project)
	w.replaceErrs = []error{notReplaced(errInjectedStop)}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) {
		t.Fatalf("answer = %v", err)
	}
	for _, backup := range []string{"older-1", "safety-1"} {
		if !strings.Contains(stopRowOf(t, w).FailureReason, backup) || !strings.Contains(outcome.Public, backup) {
			t.Errorf("%s: answer %q, page %q", backup, outcome.Public, stopRowOf(t, w).FailureReason)
		}
	}
}

// With no database left there is nothing to copy: the copy an earlier try
// named stays named while the database is rebuilt, which is what the recovery
// pass keeps after a restart, and after that fails too.
func TestInPlaceRestore_WithTheDatabaseGoneTheNamedCopyStaysNamed(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	named := "this restore has not succeeded; the data from just before it is in backup older-1"
	project.FailureReason = named
	w, restorer := newInPlaceWorld(t, project)
	w.replaceErrs = []error{errInjectedStop}
	during := ""
	w.onStopReplication = func() { during = stopRowOf(t, w).FailureReason }

	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{{}}}, "proj-a", restoreAt())

	row := stopRowOf(t, w)
	if err == nil || !strings.Contains(err.Error(), "older-1") {
		t.Errorf("answer = %v", err)
	}
	if during != named || row.FailureReason != named || row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Errorf("while replacing %q; after: %s %q", during, row.CurrentStep, row.FailureReason)
	}
}

// A time that is refused as the replacement is prepared answers with what can be restored, and the project page keeps
// the copy an earlier try named.
func TestInPlaceRestore_WithTheDatabaseGoneARefusedTimeSaysWhatCanBeRestored(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	named := "this restore has not succeeded; the data from just before it is in backup older-1"
	project.FailureReason = named
	w, restorer := newInPlaceWorld(t, project)
	w.replaceErrs = []error{notReplaced(&RestoreTargetError{"You can restore exactly a backup"})}

	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{{}}}, "proj-a", restoreAt())

	said := publicRestoreFailure(err)
	if !strings.Contains(said, "You can restore exactly a backup") || !strings.Contains(said, "older-1") {
		t.Errorf("answer %q", said)
	}
	if row := stopRowOf(t, w); row.FailureReason != named {
		t.Errorf("page %q", row.FailureReason)
	}
}

// A refusal for want of backup room keeps its own words: freeing room is what
// lets the next try copy the database.
func TestInPlaceRestore_AStoppedProjectIsToldThatThereIsNoRoomForTheCopy(t *testing.T) {
	w, restorer := newInPlaceWorld(t, stoppedProject())
	told := &alerts{}
	restorer.alerter = told
	w.backupErr = ErrNoRoomForRestoreBackup

	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{original}}, "proj-a", restoreAt())

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || !strings.HasPrefix(outcome.Public, "There is not enough free disk space right now to take the backup a restore needs first, so this try changed nothing.") {
		t.Fatalf("answer = %v", err)
	}
	if restoreSteps(w, "replace") != 0 || len(told.uncopiable) != 0 {
		t.Errorf("calls %v, staff %v", w.calls, told.uncopiable)
	}
}

// A refusal tells nothing to do that it would refuse: the answer and the
// project page name the copies and give no instruction.
func TestInPlaceRestore_ARefusalForWantOfACopyGivesNoRestoreInstruction(t *testing.T) {
	for name, format := range map[string]string{
		"not put back": RestoreNotPutBackFormat, "firewall": RestoreFirewallDownFormat, "stopped": RestoreStoppedReason + "%.0s",
	} {
		t.Run(name, func(t *testing.T) {
			project := stoppedProject()
			project.FailureReason = fmt.Sprintf(format, "older-1")
			w, restorer := newInPlaceWorld(t, project)
			w.backupErr = errInjectedStop

			err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{original}}, "proj-a", restoreAt())

			var outcome *InPlaceRestoreError
			if !errors.As(err, &outcome) || !strings.HasPrefix(outcome.Public, RestoreUncopied) {
				t.Fatalf("answer = %v", err)
			}
			for where, said := range map[string]string{"answer": outcome.Public, "page": stopRowOf(t, w).FailureReason} {
				requireNoRestoreOrder(t, where, said)
				if name != "stopped" && !strings.Contains(said, "older-1") {
					t.Errorf("%s lost the copy: %q", where, said)
				}
			}
		})
	}
}

func requireNoRestoreOrder(t *testing.T, where, said string) {
	t.Helper()
	for _, order := range []string{"restore that backup", "restore backup", "restore again"} {
		if strings.Contains(said, order) {
			t.Errorf("%s tells to %q: %q", where, order, said)
		}
	}
}

// A database left closed to its customer needs a person at once.
func TestInPlaceRestore_StaffHearAtOnceOfADatabaseThatCannotBeOpened(t *testing.T) {
	for name, arrange := range map[string]func(*inPlaceWorld){
		"the copy failed":     func(w *inPlaceWorld) { w.backupErr = errInjectedStop },
		"nothing was swapped": func(w *inPlaceWorld) { w.replaceErrs = []error{notReplaced(errInjectedStop)} },
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := newInPlaceWorld(t, inPlaceProject())
			told := &alerts{}
			restorer.alerter = told
			arrange(w)
			w.resumeErrs = []error{errInjectedStop, errInjectedStop, errInjectedStop}

			_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())

			if stopRowOf(t, w).FailureReason != RestoreWritesStillStopped || len(told.unopened) != 1 {
				t.Errorf("page %q, staff %v", stopRowOf(t, w).FailureReason, told.unopened)
			}
		})
	}
}

// A refused retry leaves the sentence the recovery pass knows a closed database
// by: once it opens, the project is running again (EXC-1219).
func TestInPlaceRestore_ARefusedRetryOfAClosedDatabaseStillLetsItOpen(t *testing.T) {
	project := stoppedProject()
	project.FailureReason = RestoreWritesStillStopped
	log, err := withWritesStopped("", "dead-run")
	if err != nil {
		t.Fatal(err)
	}
	project.RollbackLog = log
	w, restorer := newInPlaceWorld(t, project)
	w.stopped, w.backupErr = true, errInjectedStop

	_ = restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{original}}, "proj-a", restoreAt())
	recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())

	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || row.FailureReason != "" || w.stopped {
		t.Errorf("row = %s %q, closed %v", row.Status, row.FailureReason, w.stopped)
	}
}
