//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1171 on a real platform database: the pass leaves a restore that holds
// its project's advisory lock alone, and stops one nobody holds, which an
// in-place restore then takes over.
func TestInterruptedInPlaceRestoreIsStoppedOnARealPlatformDatabase(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	platform := startPlatformPostgres(ctx, t)
	enabled := true
	if err := platform.Create(&domain.DatabaseInstance{
		ProjectID: "proj-stuck", OrgID: "org-stuck", Tier: domain.Free, StorageSize: "5Gi",
		DeploymentMode: domain.ModeK8s, BackupEnabled: &enabled, Status: string(domain.StatusRestoring),
		CurrentStep: domain.RestoreStepReplacing,
	}); err != nil {
		t.Fatalf("register: %v", err)
	}
	replica := func() *ProvisioningService {
		svc := NewProvisioningService(platform, nil, k8s.NewMockClient())
		svc.SetOperationClaimer(NewAdvisoryOperationClaimer(platform.LifecycleLock))
		svc.SetKeyRevocations(platform)
		return svc
	}
	running, other := replica(), replica()
	release, claimed, err := running.Claim(ctx, "proj-stuck", OperationRestore)
	if err != nil || !claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if got := other.RecoverInterruptedInPlaceRestores(ctx); len(got) != 0 {
		t.Fatalf("a restore that holds its project was stopped: %v", got)
	}
	release()

	if got := other.RecoverInterruptedInPlaceRestores(ctx); len(got) != 1 {
		t.Fatalf("stopped %v, want proj-stuck", got)
	}
	row, err := platform.FindByProjectID("proj-stuck")
	if err != nil || row.Status != string(domain.StatusRestoring) ||
		row.CurrentStep != domain.RestoreStepRestoreStopped || row.FailureReason != InPlaceInterruptedReason {
		t.Fatalf("row %+v %v", row, err)
	}
	_, done, err := other.HoldForInPlaceRestore(ctx, "proj-stuck")
	if err != nil {
		t.Fatalf("the customer's next restore is refused: %v", err)
	}
	done()
}
