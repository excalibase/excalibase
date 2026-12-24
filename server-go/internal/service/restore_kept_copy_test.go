package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// atRebuiltCopy runs act while the restored database is being copied, the
// second backup of a run whose check failed (EXC-1271).
func atRebuiltCopy(t *testing.T, act func(w *inPlaceWorld)) (*inPlaceWorld, *InPlaceRestore) {
	t.Helper()
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.replaceErrs = []error{errors.New("the check failed")}
	copies := 0
	w.onBackup = func() {
		if copies++; copies == 2 {
			act(w)
		}
	}
	return w, restorer
}

// The row may be another's by the time a long copy ends: it is not overwritten,
// and this run replaces nothing more.
func TestInPlaceRestore_ARowTakenDuringTheCopyIsLeftAlone(t *testing.T) {
	for name, take := range map[string]struct {
		status domain.ProvisioningStage
		step   string
	}{
		"deletion":           {domain.StatusDeleting, ""},
		"marked interrupted": {domain.StatusRestoring, domain.RestoreStepRestoreStopped},
	} {
		t.Run(name, func(t *testing.T) {
			w, restorer := atRebuiltCopy(t, func(w *inPlaceWorld) {
				row := stopRowOf(t, w).Clone()
				row.Status, row.CurrentStep = string(take.status), take.step
				if err := w.instances.Update(row); err != nil {
					t.Fatal(err)
				}
			})

			_ = restorer.Restore(context.Background(), w, "proj-a", restoreAt())

			row := stopRowOf(t, w)
			if row.Status != string(take.status) || row.CurrentStep != take.step || restoreSteps(w, "replace") != 1 {
				t.Errorf("row %s %s, calls %v", row.Status, row.CurrentStep, w.calls)
			}
		})
	}
}

// A copy that cannot be restored is no copy: the database stays.
func TestInPlaceRestore_ACopyThatCannotBeRestoredKeepsTheRebuiltDatabase(t *testing.T) {
	w, restorer := atRebuiltCopy(t, func(w *inPlaceWorld) { w.safetyTargetErr = errInjectedStop })

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	if err == nil || restoreSteps(w, "replace") != 1 || stopRowOf(t, w).Status != string(domain.StatusRestoring) {
		t.Errorf("err %v, calls %v", err, w.calls)
	}
}

// The job stays in a step that says the database may have been replaced, also
// when the run ends on the copy (EXC-1268).
func TestInPlaceRestore_TheCopyOfTheRebuiltDatabaseIsPartOfRollingBack(t *testing.T) {
	var phases []string
	ctx := context.WithValue(context.Background(), restoreProgressKey{}, func(phase string) { phases = append(phases, phase) })
	w, restorer := atRebuiltCopy(t, func(w *inPlaceWorld) { w.backupErr = errInjectedStop })

	_ = restorer.Restore(ctx, w, "proj-a", restoreAt())

	if last := len(phases) - 1; last < 0 || phases[last] != domain.RestoreStepRollingBack ||
		slices.Index(phases, domain.RestoreStepReplacing) < slices.Index(phases, domain.RestoreStepSafetyBackup) {
		t.Errorf("phases %v", phases)
	}
	if n := len(slices.DeleteFunc(slices.Clone(phases), func(p string) bool { return p != domain.RestoreStepSafetyBackup })); n != 1 {
		t.Errorf("phases %v", phases)
	}
}
