package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestTheFileStoreAddsADatabaseOnlyToAProjectWithoutOne(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	inst := &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o", Status: "ACTIVE", NoDatabase: true}
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	inst.NoDatabase = false
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.FindByProjectID("p1"); !got.NoDatabase {
		t.Fatal("a plain update gave the project a database")
	}
	if err := store.RecordDatabaseChoices(&domain.DatabaseInstance{ProjectID: "p1", DocumentDB: true, StorageSize: "5Gi"}, "PAUSED"); !errors.Is(err, ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if err := store.RecordDatabaseChoices(&domain.DatabaseInstance{ProjectID: "p1", DocumentDB: true, StorageSize: "5Gi"}, "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.FindByProjectID("p1"); !got.DocumentDB || got.StorageSize != "5Gi" {
		t.Fatalf("choices not recorded: %+v", got)
	}
	if err := store.MarkDatabaseAdded("p1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.FindByProjectID("p1"); got.NoDatabase {
		t.Fatal("still no database after adding one")
	}
	if err := store.MarkDatabaseAdded("p1"); !errors.Is(err, ErrProjectHasDatabase) {
		t.Fatalf("got %v, want ErrProjectHasDatabase", err)
	}
}

// The copies an added database is created with are recorded on its row, and a request that names none leaves the row's own.
func TestApplyDatabaseChoices_RecordsTheCopiesChosen(t *testing.T) {
	two, one := 2, 1
	stored := &domain.DatabaseInstance{ProjectID: "p1", NoDatabase: true, Status: "ACTIVE", Copies: &one}
	updated, err := ApplyDatabaseChoices(stored, &domain.DatabaseInstance{Copies: &two}, "ACTIVE")
	if err != nil || updated.Copies == nil || *updated.Copies != 2 {
		t.Fatalf("copies %v err %v, want 2", updated.Copies, err)
	}
	if *stored.Copies != 1 {
		t.Error("the stored row was changed in place")
	}
	if kept, err := ApplyDatabaseChoices(stored, &domain.DatabaseInstance{}, "ACTIVE"); err != nil || kept.Copies == nil || *kept.Copies != 1 {
		t.Errorf("a request with no copies changed the row's: %v %v", kept.Copies, err)
	}
}
