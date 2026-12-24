package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1271: the rebuilt database is open to apps while it is checked. What
// they saved there is copied before a rollback removes it.

// rebuiltWorld copies the old database as safety-1 and the rebuilt one as
// checked-1, and records what the project page said at the second replace.
type rebuiltWorld struct {
	*inPlaceWorld
	copies           int
	copyErr          error
	closeErr         error
	saidWhileRemoved string
}

func (w *rebuiltWorld) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	if _, err := w.inPlaceWorld.TakeSafetyBackup(ctx, inst); err != nil {
		return "", err
	}
	w.copies++
	if w.copies == 1 {
		return "safety-1", nil
	}
	return "checked-1", w.copyErr
}

func (w *rebuiltWorld) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	err := w.inPlaceWorld.StopWrites(ctx, inst)
	if w.copies > 0 {
		return w.closeErr
	}
	return err
}

func (w *rebuiltWorld) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	if row, err := w.instances.FindByProjectID(inst.ProjectID); err == nil {
		w.saidWhileRemoved = row.FailureReason
	}
	return w.inPlaceWorld.ReplaceDatabase(ctx, inst, target)
}

func rebuiltRestore(t *testing.T) (*rebuiltWorld, *InPlaceRestore, *alerts) {
	t.Helper()
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	told := &alerts{}
	restorer.alerter = told
	return &rebuiltWorld{inPlaceWorld: w}, restorer, told
}

func restoreOf(w *rebuiltWorld, restorer *InPlaceRestore) string {
	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var outcome *InPlaceRestoreError
	if errors.As(err, &outcome) {
		return outcome.Public
	}
	return fmt.Sprint(err)
}

func TestInPlaceRestore_RowsSavedDuringAFailedCheckAreCopiedAndNamed(t *testing.T) {
	w, restorer, _ := rebuiltRestore(t)
	w.probeErrs = []error{errInjectedStop}

	said := restoreOf(w, restorer)

	calls := strings.Join(w.calls, ",")
	if !strings.Contains(calls, "probe,stop-writes,safety-backup,observed:RESTORING,stop-replication,replace") {
		t.Errorf("closed and copied before it is removed: %v", w.calls)
	}
	if !strings.Contains(said, "safety backup safety-1") || !strings.Contains(said, "in backup checked-1") {
		t.Errorf("answer = %q", said)
	}
	if !strings.Contains(w.saidWhileRemoved, "checked-1") {
		t.Errorf("the page must name the copy before the database goes: %q", w.saidWhileRemoved)
	}
}

func TestInPlaceRestore_ARebuiltDatabaseThatCannotBeCopiedIsKept(t *testing.T) {
	for name, arrange := range map[string]func(*rebuiltWorld){
		"copy fails":             func(w *rebuiltWorld) { w.copyErr = errInjectedStop },
		"closing fails":          func(w *rebuiltWorld) { w.closeErr = errInjectedStop },
		"it answers nothing now": func(w *rebuiltWorld) { w.closeErr = errors.Join(ErrNothingClosed, errInjectedStop) },
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer, told := rebuiltRestore(t)
			w.probeErrs = []error{errInjectedStop}
			arrange(w)

			said := restoreOf(w, restorer)

			row := stopRowOf(t, w.inPlaceWorld)
			if restoreSteps(w.inPlaceWorld, "replace") != 1 || row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped {
				t.Fatalf("row %s %s, calls %v", row.Status, row.CurrentStep, w.calls)
			}
			if said != fmt.Sprintf(RestoreKeptFormat, "safety-1") || row.FailureReason != said {
				t.Errorf("answer %q, page %q", said, row.FailureReason)
			}
			if len(told.uncopiable) != 1 || w.stopped {
				t.Errorf("staff %v, still closed %v", told.uncopiable, w.stopped)
			}
		})
	}
}

// A database that never became ready took no login: it needs no copy. One that
// answers after all is copied like any other.
func TestInPlaceRestore_ADatabaseThatNeverOpenedIsRolledBackWithoutACopy(t *testing.T) {
	never := fmt.Errorf("%w: %w", ErrNeverReady, errInjectedStop)
	w, restorer, _ := rebuiltRestore(t)
	w.replaceErrs, w.closeErr = []error{never}, errors.Join(ErrNothingClosed, errInjectedStop)

	said := restoreOf(w, restorer)

	if restoreSteps(w.inPlaceWorld, "replace") != 2 || w.copies != 1 || strings.Contains(said, "checked-1") {
		t.Errorf("replaces %d, copies %d, said %q", restoreSteps(w.inPlaceWorld, "replace"), w.copies, said)
	}

	late, lateRestorer, _ := rebuiltRestore(t)
	late.replaceErrs = []error{never}
	if said := restoreOf(late, lateRestorer); late.copies != 2 || !strings.Contains(said, "checked-1") {
		t.Errorf("copies %d, said %q", late.copies, said)
	}
}

func TestInPlaceRestore_APutBackThatFailsNamesBothCopies(t *testing.T) {
	w, restorer, _ := rebuiltRestore(t)
	w.probeErrs, w.replaceErrs = []error{errInjectedStop}, []error{nil, errInjectedStop}

	said := restoreOf(w, restorer)

	row := stopRowOf(t, w.inPlaceWorld)
	for _, backup := range []string{"safety-1", "checked-1"} {
		if !strings.Contains(said, backup) || !strings.Contains(row.FailureReason, backup) {
			t.Errorf("%s: answer %q, page %q", backup, said, row.FailureReason)
		}
	}
}

// Change capture that cannot be restarted says nothing against the database:
// the restore is finished, and the capture is repaired afterwards.
func TestInPlaceRestore_AFailedCaptureRestartDoesNotRollBack(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.failOnce = map[string]error{"restart-replication": errInjectedStop}

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore = %v", err)
	}

	row := stopRowOf(t, w)
	if restoreSteps(w, "replace") != 1 || row.Status != string(domain.StatusActive) || !slices.Contains(w.calls, "announce") {
		t.Fatalf("row %s, calls %v", row.Status, w.calls)
	}
	recovery := recoveryOf(w, nil)
	recovery.SetRestoreCaptureRestarter(w.RestartReplication)
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	if n := restoreSteps(w, "restart-replication"); n != 2 {
		t.Errorf("capture restarted %d times, want once more by the pass", n)
	}
}

// A later refusal keeps naming the copy that holds what was saved during the
// check, beside the first and the newest.
func TestCopiesNamedKeepsTheCopyOfTheCheckedDatabase(t *testing.T) {
	said := fmt.Sprintf(RestoreNotPutBackFormat, "a") + fmt.Sprintf(RestoreCheckedCopyFormat, "b") + fmt.Sprintf(RestoreAlsoCopiedFormat, "c")
	want := fmt.Sprintf(RestoreHeldFormat, "a") + fmt.Sprintf(RestoreCheckedCopyFormat, "b") + fmt.Sprintf(RestoreAlsoCopiedFormat, "c")
	if got := copiesNamed(said); got != want {
		t.Errorf("got %q", got)
	}
	if got := copiesNamed(want); got != want {
		t.Errorf("said again: %q", got)
	}
	two := fmt.Sprintf(RestoreNotPutBackFormat, "a") + fmt.Sprintf(RestoreCheckedCopyFormat, "b")
	if got := copiesNamed(two); got != fmt.Sprintf(RestoreHeldFormat, "a")+fmt.Sprintf(RestoreCheckedCopyFormat, "b") {
		t.Errorf("got %q", got)
	}
}
