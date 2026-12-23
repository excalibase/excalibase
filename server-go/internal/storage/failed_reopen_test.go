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

// retryStart is the one write a retry makes on a failed project: the reopened row, building.
func retryStart(t *testing.T, store *FileSystemStore, projectID string, tier domain.TierType, maxProjects int) error {
	t.Helper()
	inst, err := store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return ErrProjectNotFound
	}
	building := inst.Clone()
	if reopened, err := ApplyReopenFailed(inst, tier); err == nil {
		building = reopened
	}
	building.Status, building.CurrentStage = string(domain.StatusProvisioning), domain.StageValidating
	return store.StartDatabaseAdd(building, rowFailed, maxProjects)
}

// EXC-762: a rolled-back failed project starts building again as a project
// without a database, in one write.
func TestFileSystemStore_ARetryStartsFromAFailedProject(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(failedProject("p")); err != nil {
		t.Fatal(err)
	}

	if err := retryStart(t, store, "p", domain.Standard, 0); err != nil {
		t.Fatalf("retry: %v", err)
	}
	got, _ := store.FindByProjectID("p")
	if got.Status != string(domain.StatusProvisioning) || !got.NoDatabase || got.Tier != domain.Standard {
		t.Fatalf("row %+v, want PROVISIONING, no database, on the new plan", got)
	}
	if got.Host != "" || got.Port != nil || got.DatabaseName != "" || got.Username != "" {
		t.Fatalf("row keeps connection details of the failed build: %+v", got)
	}
}

func TestFileSystemStore_ARetryRefusesWhatIsNotFailed(t *testing.T) {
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
		if err := retryStart(t, store, inst.ProjectID, domain.Free, 0); !errors.Is(err, ErrProjectStatusChanged) {
			t.Fatalf("%s: got %v, want ErrProjectStatusChanged", inst.ProjectID, err)
		}
	}
	if err := retryStart(t, store, "missing", domain.Free, 0); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing: got %v", err)
	}
}

// A failed project holds no slot (EXC-1096), so retrying it takes one: with the org full the retry is refused
// and the project stays FAILED; with a slot free it goes ahead.
func TestFileSystemStore_ARetryNeedsAFreeSlot(t *testing.T) {
	store, err := NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(failedProject("p")); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "live", OrgID: "o", Tier: domain.Free, Status: rowActive}); err != nil {
		t.Fatal(err)
	}

	if err := retryStart(t, store, "p", domain.Free, 1); !errors.Is(err, ErrOrgProjectLimitReached) {
		t.Fatalf("a full org must refuse the retry, got %v", err)
	}
	if got, _ := store.FindByProjectID("p"); got.Status != rowFailed {
		t.Fatalf("a refused retry must leave the project FAILED, got %s", got.Status)
	}
	if err := retryStart(t, store, "p", domain.Free, 2); err != nil {
		t.Fatalf("a free slot must admit the retry: %v", err)
	}
}
