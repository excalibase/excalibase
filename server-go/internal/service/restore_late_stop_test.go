package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1284: while the closing edit of a stopped write stop still runs, the recovery pass leaves the project
// reading "not open", tells staff, and tries again.
func TestAProjectWhoseClosingEditStillRunsIsNeverReadAsActive(t *testing.T) {
	adapter, db, inst := stoppedHalfway(t)
	_, store, _, _, _ := setupDockerAdapter(t)
	inst.OrgID, inst.DeploymentMode, inst.DBType = "org", domain.ModeDocker, domain.PostgreSQL
	inst.Status, inst.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepStoppingWrites
	log, err := withWritesStopped("", newStopRun())
	if err != nil {
		t.Fatal(err)
	}
	inst.RollbackLog = log
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	told := &alerts{}
	svc := NewProvisioningService(store, nil, nil)
	svc.SetRestoreAlerter(told)
	svc.SetRestoreWriteResumer(adapter.ResumeWrites)

	pass := func(limit time.Duration) *domain.DatabaseInstance {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		svc.RecoverInterruptedInPlaceRestores(ctx)
		row, err := store.FindByProjectID(inst.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	row := pass(200 * time.Millisecond)
	if domain.IsActive(row.Status) || row.FailureReason != RestoreWritesStillStopped || len(told.unopened) != 1 {
		t.Fatalf("status %s, reason %q, staff told %d times", row.Status, row.FailureReason, len(told.unopened))
	}
	close(db.release)
	<-db.landed
	if row = pass(5 * time.Second); !domain.IsActive(row.Status) || db.shut() {
		t.Errorf("after the edit ended: status %s, closed %v", row.Status, db.shut())
	}
}
