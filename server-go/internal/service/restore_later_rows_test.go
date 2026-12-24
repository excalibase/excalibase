package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1286: a restore that stopped answering leaves the page naming the backup
// from before it, while the database may hold newer rows. The page says they
// are saved before anything replaces them, and the name of that backup stays.

// interruptedAt is a project whose restore died while replacing, its row
// naming reason.
func interruptedAt(reason string) *domain.DatabaseInstance {
	p := inPlaceProject()
	p.Status, p.CurrentStep, p.FailureReason = string(domain.StatusRestoring), domain.RestoreStepReplacing, reason
	return p
}

func TestInterruptedRestoreSaysLaterRowsAreSavedBeforeTheyAreReplaced(t *testing.T) {
	held := fmt.Sprintf(RestoreHeldFormat, "b-1")
	named := held + RestoreLaterRowsReason
	passes := map[string]func(*inPlaceWorld){
		"recovery pass": func(w *inPlaceWorld) {
			recoveryOf(w, nil).RecoverInterruptedInPlaceRestores(context.Background())
		},
		"job sweeper": func(w *inPlaceWorld) {
			NewRestoreOrchestrator(RestoreOrchestratorConfig{Instances: w.instances}).
				markTargetInterrupted(domain.RestoreJob{ID: "j", NewProjectID: "proj-a", Mode: domain.RestoreModeInPlace})
		},
	}
	for name, pass := range passes {
		for reason, want := range map[string]string{held: named, named: named, "": InPlaceInterruptedReason} {
			t.Run(name+"/"+reason, func(t *testing.T) {
				w, _ := newInPlaceWorld(t, interruptedAt(reason))

				pass(w)
				pass(w)

				row := stopRowOf(t, w)
				if row.CurrentStep != domain.RestoreStepRestoreStopped || row.FailureReason != want {
					t.Errorf("row = %s %q, want %q", row.CurrentStep, row.FailureReason, want)
				}
			})
		}
	}
}

// Only a run in flight gains the words: a project already stopped keeps its own.
func TestInterruptedSweepLeavesAStoppedProjectsSentenceAlone(t *testing.T) {
	project := stoppedProject()
	project.FailureReason = fmt.Sprintf(RestoreKeptFormat, "b-1")
	w, _ := newInPlaceWorld(t, project)

	NewRestoreOrchestrator(RestoreOrchestratorConfig{Instances: w.instances}).
		markTargetInterrupted(domain.RestoreJob{ID: "j", NewProjectID: "proj-a", Mode: domain.RestoreModeInPlace})

	if row := stopRowOf(t, w); row.FailureReason != project.FailureReason {
		t.Errorf("row = %q", row.FailureReason)
	}
}

func savedIDs(t *testing.T, w *inPlaceWorld) []string {
	t.Helper()
	var ids []string
	for _, saved := range SavedCopies(stopRowOf(t, w).RollbackLog) {
		if saved.WrittenUntil == "" {
			t.Errorf("%s says no time", saved.BackupID)
		}
		ids = append(ids, saved.BackupID)
	}
	return ids
}

// The copy a stopped project's restore takes is named before anything is
// replaced, and after the restore succeeded.
func TestRestoreOfAStoppedProjectKeepsTheNameOfTheCopyItTook(t *testing.T) {
	project := stoppedProject()
	project.FailureReason = fmt.Sprintf(RestoreHeldFormat, "older-1") + RestoreLaterRowsReason
	w, restorer := newInPlaceWorld(t, project)
	var whileReplacing []string
	w.onStopReplication = func() { whileReplacing = savedIDs(t, w) }

	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{original}}, "proj-a", restoreAt())
	if err != nil {
		t.Fatalf("Restore = %v", err)
	}

	if row := stopRowOf(t, w); row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Fatalf("row = %s %q", row.Status, row.FailureReason)
	}
	want := []string{"safety-1"}
	if got := savedIDs(t, w); !slices.Equal(got, want) || !slices.Equal(whileReplacing, want) {
		t.Errorf("saved %v, while replacing %v", got, whileReplacing)
	}
}

// A running project's restore closes its database first: its copy holds
// everything, and nothing is added to the project.
func TestRestoreOfARunningProjectRecordsNoSavedCopy(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())

	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore = %v", err)
	}

	if got := savedIDs(t, w); len(got) != 0 {
		t.Errorf("saved %v", got)
	}
}

// The newest five stay, beside every other record on the project.
func TestSavedCopiesKeepTheNewestAndOtherRecords(t *testing.T) {
	log, err := withWritesStopped("", "run")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 7 {
		if log, err = withSavedCopy(log, fmt.Sprintf("b-%d", i), "2026-12-25T01:00:00Z"); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for _, saved := range SavedCopies(log) {
		ids = append(ids, saved.BackupID)
	}
	if want := []string{"b-2", "b-3", "b-4", "b-5", "b-6"}; !slices.Equal(ids, want) || stopOwner(log) != "run" {
		t.Errorf("saved %v, stop of %q", ids, stopOwner(log))
	}
	if strings.Contains(log, "b-1") {
		t.Errorf("an old copy stays: %s", log)
	}
}
