package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	rowFailed = "FAILED"
	rowActive = "ACTIVE"
)

func failedProject(id string) *domain.DatabaseInstance {
	port := 5432
	return &domain.DatabaseInstance{
		ProjectID: id, OrgID: "o", Tier: domain.Free, Status: rowFailed, CurrentStage: domain.StageFailed,
		Host: "h", Port: &port, DatabaseName: "app", Username: "u",
		FailureReason: "boom", FailureStage: domain.StageWaitingForReady, RollbackLog: `[{"name":"x","ok":true}]`,
	}
}

// EXC-762: a rolled-back failed project becomes a project without a database
// in one step, so the add-database path can build onto it.
func TestFileSystemStore_ReopenFailedForDatabase(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(failedProject("p")); err != nil {
		t.Fatal(err)
	}

	if err := store.ReopenFailedForDatabase("p", domain.Standard); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, _ := store.FindByProjectID("p")
	if got.Status != rowActive || got.CurrentStage != domain.StageCompleted || !got.NoDatabase || got.Tier != domain.Standard {
		t.Fatalf("reopened row %+v, want ACTIVE, COMPLETED, no database, on the new plan", got)
	}
	if got.Host != "" || got.Port != nil || got.DatabaseName != "" || got.Username != "" {
		t.Fatalf("reopened row keeps connection details of the failed build: %+v", got)
	}
	if got.FailureReason != "boom" || got.RollbackLog == "" {
		t.Fatalf("reopened row lost the failure it is recovering from: %+v", got)
	}
}

func TestFileSystemStore_ReopenFailedForDatabaseRefusesWhatIsNotFailed(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	active := failedProject("active")
	active.Status, active.CurrentStage = rowActive, domain.StageCompleted
	withoutDatabase := failedProject("nodb")
	withoutDatabase.NoDatabase = true
	for _, inst := range []*domain.DatabaseInstance{active, withoutDatabase} {
		if err := store.Create(inst); err != nil {
			t.Fatal(err)
		}
		if err := store.ReopenFailedForDatabase(inst.ProjectID, domain.Free); !errors.Is(err, ErrProjectStatusChanged) {
			t.Fatalf("%s: got %v, want ErrProjectStatusChanged", inst.ProjectID, err)
		}
	}
	if err := store.ReopenFailedForDatabase("missing", domain.Free); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing: got %v", err)
	}
}

func TestFileSystemStore_ReturnReopenedToFailed(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(failedProject("p")); err != nil {
		t.Fatal(err)
	}
	if err := store.ReopenFailedForDatabase("p", domain.Free); err != nil {
		t.Fatal(err)
	}
	if err := store.ReturnReopenedToFailed("p"); err != nil {
		t.Fatalf("return: %v", err)
	}
	got, _ := store.FindByProjectID("p")
	if got.Status != rowFailed || got.CurrentStage != domain.StageFailed || got.NoDatabase || got.FailureReason != "boom" {
		t.Fatalf("returned row %+v, want FAILED with a database again and the failure kept", got)
	}
	// Only a reopened row goes back: an ACTIVE project that has a database does not.
	active := failedProject("live")
	active.Status, active.CurrentStage = rowActive, domain.StageCompleted
	if err := store.Create(active); err != nil {
		t.Fatal(err)
	}
	if err := store.ReturnReopenedToFailed("live"); !errors.Is(err, ErrProjectStatusChanged) {
		t.Fatalf("a live project: got %v, want ErrProjectStatusChanged", err)
	}
}

// A project with no database but no failure on record is not a reopened failed
// one, so the return refuses it.
func TestFileSystemStore_ReturnReopenedRefusesAProjectWithNoFailureOnRecord(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bare := failedProject("bare")
	bare.Status, bare.CurrentStage, bare.NoDatabase, bare.FailureReason = rowActive, domain.StageCompleted, true, ""
	if err := store.Create(bare); err != nil {
		t.Fatal(err)
	}
	if err := store.ReturnReopenedToFailed("bare"); !errors.Is(err, ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
}
