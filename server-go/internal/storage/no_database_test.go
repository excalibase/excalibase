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
	if err := store.StartDatabaseAdd(&domain.DatabaseInstance{ProjectID: "p1", DocumentDB: true, StorageSize: "5Gi", Status: "PROVISIONING"}, "PAUSED", 0); !errors.Is(err, ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if err := store.StartDatabaseAdd(&domain.DatabaseInstance{ProjectID: "p1", DocumentDB: true, StorageSize: "5Gi", Status: "PROVISIONING"}, "ACTIVE", 0); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.FindByProjectID("p1"); !got.DocumentDB || got.StorageSize != "5Gi" {
		t.Fatalf("choices not recorded: %+v", got)
	}
	if err := store.ActivateAddedDatabase(activated(store), "ACTIVE"); !errors.Is(err, ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if err := store.ActivateAddedDatabase(activated(store), "PROVISIONING"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.FindByProjectID("p1"); got.NoDatabase {
		t.Fatal("still no database after adding one")
	}
	if err := store.ActivateAddedDatabase(activated(store), "PROVISIONING"); !errors.Is(err, ErrProjectHasDatabase) {
		t.Fatalf("got %v, want ErrProjectHasDatabase", err)
	}
}

// activated is the stored row as a finished add writes it.
func activated(store InstanceStore) *domain.DatabaseInstance {
	row, _ := store.FindByProjectID("p1")
	return row
}

// The copies an added database is created with are recorded on its row, and a request that names none leaves the row's own.
func TestApplyStartDatabaseAdd_RecordsTheCopiesChosen(t *testing.T) {
	two, one := 2, 1
	stored := &domain.DatabaseInstance{ProjectID: "p1", NoDatabase: true, Status: "ACTIVE", Copies: &one}
	rows := map[string]*domain.DatabaseInstance{"p1": stored}
	updated, err := ApplyStartDatabaseAdd(rows, &domain.DatabaseInstance{ProjectID: "p1", Copies: &two}, "ACTIVE", 0)
	if err != nil || updated.Copies == nil || *updated.Copies != 2 {
		t.Fatalf("copies %v err %v, want 2", updated.Copies, err)
	}
	if *stored.Copies != 1 {
		t.Error("the stored row was changed in place")
	}
	if kept, err := ApplyStartDatabaseAdd(rows, &domain.DatabaseInstance{ProjectID: "p1"}, "ACTIVE", 0); err != nil || kept.Copies == nil || *kept.Copies != 1 {
		t.Errorf("a request with no copies changed the row's: %v %v", kept.Copies, err)
	}
}
