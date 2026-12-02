package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func copiesStore(t *testing.T, status string) *FileSystemStore {
	t.Helper()
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", OrgID: "o", DBType: domain.PostgreSQL, Tier: domain.Free, Status: status}); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestFileSystemStore_UpdateCopiesOnlyWhileTheStatusIsWhatWasRead(t *testing.T) {
	store := copiesStore(t, "ACTIVE")
	if err := store.UpdateCopiesIfStatus("p1", 3, "ACTIVE"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.FindByProjectID("p1"); got.Copies == nil || *got.Copies != 3 {
		t.Fatalf("copies %v, want 3", got.Copies)
	}
	if err := store.UpdateCopiesIfStatus("p1", 2, "PAUSED"); !errors.Is(err, ErrProjectStatusChanged) {
		t.Errorf("a changed status was written over: %v", err)
	}
	if err := store.UpdateCopiesIfStatus("nope", 2, "ACTIVE"); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("a missing project: %v", err)
	}
	if got, _ := store.FindByProjectID("p1"); *got.Copies != 3 {
		t.Errorf("a refused write changed the copies to %d", *got.Copies)
	}
}

func TestFileSystemStore_FillCopiesNeverOverwritesAChoice(t *testing.T) {
	store := copiesStore(t, "ACTIVE")
	if filled, err := store.FillCopiesIfUnset("p1", 2); err != nil || !filled {
		t.Fatalf("first fill: %v %v", filled, err)
	}
	if filled, err := store.FillCopiesIfUnset("p1", 3); err != nil || filled {
		t.Fatalf("second fill: %v %v, want no change", filled, err)
	}
	if got, _ := store.FindByProjectID("p1"); *got.Copies != 2 {
		t.Errorf("copies %d, want 2", *got.Copies)
	}
	if _, err := store.FillCopiesIfUnset("nope", 1); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("a missing project: %v", err)
	}
}
