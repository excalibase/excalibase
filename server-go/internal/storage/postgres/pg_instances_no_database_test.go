//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func databaseLessRow(projectID, orgID string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{
		ProjectID: projectID, ProjectName: projectID, OrgID: orgID, OwnerID: "user-" + orgID,
		Tier: domain.Free, Namespace: orgID + "-" + projectID, DeploymentMode: domain.ModeK8s,
		Status: "ACTIVE", NoDatabase: true,
	}
}

func TestInstances_AProjectWithoutADatabaseReadsBackThatWay(t *testing.T) {
	store := testStore(t)
	if err := store.Create(databaseLessRow("proj-nodb0001", "org-nodb")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Create(instanceRow("proj-nodb0002", "org-nodb")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got, _ := store.FindByProjectID("proj-nodb0001"); got == nil || !got.NoDatabase {
		t.Fatalf("a project created without a database reads back with one: %+v", got)
	}
	if got, _ := store.FindByProjectID("proj-nodb0002"); got == nil || got.NoDatabase {
		t.Fatalf("a project created with a database reads back without one: %+v", got)
	}
}

// A plain update never flips the flag either way: only adding a database
// clears it, and nothing sets it again.
func TestInstances_UpdateLeavesTheDatabaseFlagAlone(t *testing.T) {
	store := testStore(t)
	inst := databaseLessRow("proj-nodb0003", "org-nodb")
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	inst.NoDatabase = false
	if err := store.Update(inst); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got, _ := store.FindByProjectID(inst.ProjectID); !got.NoDatabase {
		t.Fatal("an update gave a project a database it never got")
	}
}

// addingRow is the row an add's one write records: the project building its database.
func addingRow(inst *domain.DatabaseInstance) *domain.DatabaseInstance {
	row := inst.Clone()
	row.Status, row.CurrentStage, row.NoDatabase = string(domain.StatusProvisioning), domain.StageValidating, true
	return row
}

func TestInstances_RecordingTheDatabaseChoicesNeedsAProjectWithoutOne(t *testing.T) {
	store := testStore(t)
	inst := databaseLessRow("proj-nodb0004", "org-nodb")
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	inst.DocumentDB = true
	inst.StorageClass = "fast"
	inst.StorageSize = "5Gi"
	inst.Parameters = map[string]string{"work_mem": "8MB"}
	if err := store.StartDatabaseAdd(addingRow(inst), "ACTIVE", 0); err != nil {
		t.Fatalf("StartDatabaseAdd: %v", err)
	}
	got, _ := store.FindByProjectID(inst.ProjectID)
	if !got.DocumentDB || got.StorageClass != "fast" || got.StorageSize != "5Gi" || got.Parameters["work_mem"] != "8MB" {
		t.Fatalf("choices not recorded: %+v", got)
	}

	// Refused on the status, so neither half of the write lands.
	inst.Host = "db-host"
	if err := store.ActivateAddedDatabase(inst, "ACTIVE"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
	if got, _ := store.FindByProjectID(inst.ProjectID); !got.NoDatabase || got.Host != "" {
		t.Fatalf("a refused activation wrote part of itself: %+v", got)
	}
	if err := store.ActivateAddedDatabase(inst, "PROVISIONING"); err != nil {
		t.Fatalf("ActivateAddedDatabase: %v", err)
	}
	if got, _ := store.FindByProjectID(inst.ProjectID); got.NoDatabase || got.Host != "db-host" {
		t.Fatalf("the row and its database were not both written: %+v", got)
	}

	// Once the database exists its create-time choices are fixed again.
	inst.DocumentDB = false
	if err := store.StartDatabaseAdd(addingRow(inst), "PROVISIONING", 0); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("rewriting a live database's choices: got %v, want ErrProjectHasDatabase", err)
	}
	if err := store.ActivateAddedDatabase(inst, "ACTIVE"); !errors.Is(err, storage.ErrProjectHasDatabase) {
		t.Fatalf("adding a second database: got %v, want ErrProjectHasDatabase", err)
	}
}

func TestInstances_RecordingTheDatabaseChoicesIsPinnedToTheExpectedStatus(t *testing.T) {
	store := testStore(t)
	inst := databaseLessRow("proj-nodb0005", "org-nodb")
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.StartDatabaseAdd(addingRow(inst), "PAUSED", 0); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("got %v, want ErrProjectStatusChanged", err)
	}
}

// A rollback retry writes its two fields and leaves the rest of the row alone.
func TestInstances_RecordRollbackRetryWritesOnlyWhatItOwns(t *testing.T) {
	store := testStore(t)
	inst := databaseLessRow("proj-nodb0900", "org-nodb")
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	protected := true
	inst.DeletionProtection = &protected
	if err := store.Update(inst); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := store.RecordRollbackRetry(inst.ProjectID, `[{"name":"x","ok":true}]`, "why", "ACTIVE"); err != nil {
		t.Fatalf("RecordRollbackRetry: %v", err)
	}
	got, _ := store.FindByProjectID(inst.ProjectID)
	if got.RollbackLog != `[{"name":"x","ok":true}]` || got.FailureReason != "why" {
		t.Fatalf("written: log=%q reason=%q", got.RollbackLog, got.FailureReason)
	}
	if got.DeletionProtection == nil || !*got.DeletionProtection {
		t.Fatal("deletion protection was overwritten")
	}
	if err := store.RecordRollbackRetry(inst.ProjectID, "[]", "", "FAILED"); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("a stale status: %v, want ErrProjectStatusChanged", err)
	}
}

// A row a teardown owns is the teardown's, even when the caller expects its status.
func TestInstances_RecordRollbackRetryRefusesARowBeingDeleted(t *testing.T) {
	store := testStore(t)
	inst := databaseLessRow("proj-nodb0903", "org-nodb")
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := store.BeginDeletion(inst.ProjectID, nil); err != nil {
		t.Fatalf("BeginDeletion: %v", err)
	}
	if err := store.RecordRollbackRetry(inst.ProjectID, "[]", "why", string(domain.StatusDeleting)); !errors.Is(err, storage.ErrProjectDeleting) {
		t.Fatalf("got %v, want ErrProjectDeleting", err)
	}
}

// The row a restore records when it cannot remove what it created.
func TestInstances_AFailedRestoreRecordIsCreatedAndReadsBack(t *testing.T) {
	store := testStore(t)
	row := databaseLessRow("proj-nodb0901", "org-nodb")
	row.NoDatabase = false
	row.Status, row.CurrentStage = "FAILED", domain.StageFailed
	row.RestoredFromProjectID = "proj-nodb0902"
	row.RollbackLog = `[{"name":"delete restore namespace","ok":false,"error":"x"}]`
	if err := store.Create(row); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, _ := store.FindByProjectID(row.ProjectID)
	if got == nil || got.Status != "FAILED" || got.RollbackLog != row.RollbackLog || got.RestoredFromProjectID != "proj-nodb0902" {
		t.Fatalf("read back %+v", got)
	}
}
