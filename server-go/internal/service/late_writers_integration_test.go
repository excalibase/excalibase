//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The holder's server dies instead of letting go: the promotion's record is ended all the same.
func TestSettlingAPromotionEndsWhenTheHolderDies(t *testing.T) {
	ctx := context.Background()
	one, url := pgstore.NewWithURL(t)
	two, err := postgres.New(url)
	if err != nil {
		t.Fatal(err)
	}
	defer two.Close()
	if _, got, err := NewAdvisoryOperationClaimer(two.LifecycleLock).Claim(ctx, graceProject, OperationPause); err != nil || !got {
		t.Fatal(got, err)
	}
	svc := &ProvisioningService{store: one, k8sClient: k8s.NewMockClient()}
	svc.SetOperationClaimer(NewAdvisoryOperationClaimer(one.LifecycleLock))
	saveActiveProject(t, svc, graceProject)
	row, _ := one.FindByProjectID(graceProject)
	row.CurrentStage, row.CurrentStep = domain.StagePromoting, promotingStep(replicaSrcID)
	if err := one.Update(row); err != nil {
		t.Fatal(err)
	}
	if svc.settleMarkedPrimary(ctx, row) {
		t.Fatal("settled while the other server holds the project")
	}
	if _, err := one.DB().Exec(`SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND pid <> pg_backend_pid()`); err != nil {
		t.Fatal(err)
	}
	settled := false
	for from := time.Now(); !settled && time.Since(from) < 10*time.Second; time.Sleep(20 * time.Millisecond) {
		settled = svc.settleMarkedPrimary(ctx, row)
	}
	if now, _ := one.FindByProjectID(graceProject); !settled || now.CurrentStep != promotedStep(replicaSrcID) {
		t.Fatalf("left half done: settled %t, step %q", settled, now.CurrentStep)
	}
}
