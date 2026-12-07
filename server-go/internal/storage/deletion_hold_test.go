package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-946: the sibling a scheduled row waits for is written only while it is scheduled, and the claim clears it.
func TestFileSystemStoreRecordsWhatHoldsADeletionUntilTheClaim(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	inst := liveRow()
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.RecordDeletionHeldBy(inst.ProjectID, "proj-2"); !errors.Is(err, ErrProjectStatusChanged) {
		t.Fatalf("a live row: got %v, want ErrProjectStatusChanged", err)
	}
	inst.Status = string(domain.StatusPendingDeletion)
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordDeletionHeldBy(inst.ProjectID, "proj-2"); err != nil {
		t.Fatalf("record: %v", err)
	}
	if row, _ := store.FindByProjectID(inst.ProjectID); row.DeletionHeldBy != "proj-2" {
		t.Fatalf("deletionHeldBy %q, want proj-2", row.DeletionHeldBy)
	}
	if _, err := store.BeginDeletion(inst.ProjectID, nil); err != nil {
		t.Fatalf("claim: %v", err)
	}
	if row, _ := store.FindByProjectID(inst.ProjectID); row.DeletionHeldBy != "" {
		t.Fatalf("deletionHeldBy %q survived the claim", row.DeletionHeldBy)
	}
}
