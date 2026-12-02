//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func intPointer(value int) *int { return &value }

// EXC-952: the copies a database was created with are stored and read back.
func TestInstances_CopiesRoundTripAndNullReadsBackNil(t *testing.T) {
	store := testStore(t)
	three := instanceRow("proj-copies3", "org-copies")
	three.Copies = intPointer(3)
	unset := instanceRow("proj-copiesn", "org-copies")
	for _, inst := range []*domain.DatabaseInstance{three, unset} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create %s: %v", inst.ProjectID, err)
		}
	}
	got, _ := store.FindByProjectID("proj-copies3")
	if got == nil || got.Copies == nil || *got.Copies != 3 {
		t.Fatalf("copies read back %v, want 3", got)
	}
	none, _ := store.FindByProjectID("proj-copiesn")
	if none == nil || none.Copies != nil {
		t.Errorf("an unset copies must read back nil, got %v", none)
	}
}

// A general Update never changes the copies; only the copies write does.
func TestInstances_UpdateLeavesCopiesAlone(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-copiesu", "org-copies")
	inst.Copies = intPointer(2)
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	inst.Copies = intPointer(3)
	if err := store.Update(inst); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ := store.FindByProjectID(inst.ProjectID)
	if got.Copies == nil || *got.Copies != 2 {
		t.Errorf("Update rewrote copies to %v, want 2", got.Copies)
	}
	if err := store.UpdateCopiesIfStatus(inst.ProjectID, 3, inst.Status); err != nil {
		t.Fatalf("UpdateCopiesIfStatus: %v", err)
	}
	got, _ = store.FindByProjectID(inst.ProjectID)
	if *got.Copies != 3 {
		t.Errorf("copies = %d, want 3", *got.Copies)
	}
	if err := store.UpdateCopiesIfStatus(inst.ProjectID, 1, "PAUSED"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Errorf("a changed status must refuse the write, got %v", err)
	}
}

// The lazy fill writes only into a NULL, so it can never overwrite a choice.
func TestInstances_FillCopiesIfUnsetOnlyFillsNull(t *testing.T) {
	store := testStore(t)
	unset := instanceRow("proj-fill1", "org-copies")
	chosen := instanceRow("proj-fill2", "org-copies")
	chosen.Copies = intPointer(2)
	for _, inst := range []*domain.DatabaseInstance{unset, chosen} {
		if err := store.Create(inst); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	if filled, err := store.FillCopiesIfUnset("proj-fill1", 3); err != nil || !filled {
		t.Fatalf("fill an unset row: filled=%v err=%v", filled, err)
	}
	if filled, err := store.FillCopiesIfUnset("proj-fill2", 3); err != nil || filled {
		t.Fatalf("fill a chosen row: filled=%v err=%v, want no write", filled, err)
	}
	got, _ := store.FindByProjectID("proj-fill2")
	if *got.Copies != 2 {
		t.Errorf("a chosen value was overwritten with %d", *got.Copies)
	}
}

// The row holds what runs: an Enterprise database of the days before per-database
// copies runs 5, and its row must be writable (the most one can choose is 3).
func TestInstances_ARowMayHoldTheFiveCopiesAnEnterprisePlanRuns(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-copies5", "org-copies")
	inst.Copies = intPointer(5)
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create with 5 copies: %v", err)
	}
	if err := store.UpdateCopiesIfStatus(inst.ProjectID, 3, inst.Status); err != nil {
		t.Fatalf("UpdateCopiesIfStatus: %v", err)
	}
	if err := store.UpdateCopiesIfStatus(inst.ProjectID, 6, inst.Status); err == nil {
		t.Error("6 copies were accepted")
	}
}
