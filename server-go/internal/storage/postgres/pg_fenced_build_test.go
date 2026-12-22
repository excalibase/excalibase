//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1048: the recovery fences an interrupted create as FAILED before it removes anything, then records only
// the removal. The create's own ACTIVE write, pinned to PROVISIONING, is refused after the fence.
func TestInstances_AFencedBuildCannotBeActivated(t *testing.T) {
	store := testStore(t)
	inst := instanceRow("proj-fence001", "org-fence")
	inst.Status, inst.CurrentStage = string(domain.StatusProvisioning), domain.StageWaitingForReady
	if err := store.Create(inst); err != nil {
		t.Fatalf("Create: %v", err)
	}
	build, err := store.FindByProjectID(inst.ProjectID)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	fenced := build.Clone()
	fenced.Status, fenced.CurrentStage = string(domain.StageFailed), domain.StageFailed
	fenced.FailureReason, fenced.RollbackLog = "interrupted", `[{"name":"removal","ok":false}]`
	if err := store.UpdateIfStatus(fenced, string(domain.StatusProvisioning)); err != nil {
		t.Fatalf("fence: %v", err)
	}

	build.Status, build.CurrentStage = string(domain.StatusActive), domain.StageCompleted
	if err := store.UpdateIfStatus(build, string(domain.StatusProvisioning)); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("activation after the fence: got %v, want ErrProjectStatusChanged", err)
	}

	done := `[{"name":"removal","ok":true}]`
	if err := store.RecordRollbackRetry(inst.ProjectID, done, "interrupted", string(domain.StageFailed)); err != nil {
		t.Fatalf("record the removal: %v", err)
	}
	after, err := store.FindByProjectID(inst.ProjectID)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if after.Status != string(domain.StageFailed) || after.RollbackLog != done || after.FailureReason != "interrupted" {
		t.Fatalf("row %s %q %q", after.Status, after.RollbackLog, after.FailureReason)
	}
}
