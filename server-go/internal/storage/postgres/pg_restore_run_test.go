//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1219: a restore writes only while the row is still the one it closed.
func TestUpdateRestoreRunLandsOnlyForTheRunThatOwnsTheRow(t *testing.T) {
	store := testStore(t)
	row := &domain.DatabaseInstance{ProjectID: "proj-run", OrgID: "org", ProjectName: "run", Status: string(domain.StatusRestoring),
		CurrentStep: domain.RestoreStepStoppingWrites, RollbackLog: "mine"}
	if err := store.Create(row); err != nil {
		t.Fatal(err)
	}
	next := row.Clone()
	next.CurrentStep = domain.RestoreStepReplacing
	for name, held := range map[string]struct{ step, log string }{
		"another run": {domain.RestoreStepStoppingWrites, "theirs"},
		"moved on":    {domain.RestoreStepRestoreStopped, "mine"},
	} {
		if err := store.UpdateRestoreRun(next, held.step, held.log); !errors.Is(err, storage.ErrProjectStatusChanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := store.UpdateRestoreRun(next, domain.RestoreStepStoppingWrites, "mine"); err != nil {
		t.Fatalf("own run: %v", err)
	}
	stored, err := store.FindByProjectID("proj-run")
	if err != nil || stored.CurrentStep != domain.RestoreStepReplacing {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
}
