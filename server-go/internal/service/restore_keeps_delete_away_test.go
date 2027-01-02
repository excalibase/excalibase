package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// leasedRestore is a restore that holds the project's own lease, as a running server's does.
type leasedRestore struct {
	*inPlaceWorld
	svc *ProvisioningService
}

func (p leasedRestore) HoldForInPlaceRestore(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
	p.record("hold")
	return p.svc.holdProject(ctx, projectID, OperationRestore, admitInPlaceRestore)
}

// restoredBeside runs one restore to its end and calls click before three of its steps. It answers what the restore did.
func restoredBeside(t *testing.T, click func(svc *ProvisioningService, status func() string)) []string {
	t.Helper()
	project := inPlaceProject()
	project.DeletionProtection = boolPtr(false)
	w, _ := newInPlaceWorld(t, project)
	svc := NewProvisioningService(w.instances, nil, nil)
	svc.SetOperationClaimer(openJobs(false, false, nil))
	status := func() string {
		inst, err := w.instances.FindByProjectID("proj-a")
		if err != nil {
			t.Fatal(err)
		}
		return inst.Status
	}
	clicks := func() { click(svc, status) }
	w.onStop, w.onBackup, w.onStopReplication = func(context.Context) { clicks() }, clicks, clicks
	restorer := NewInPlaceRestore(InPlaceRestoreConfig{Projects: leasedRestore{w, svc}, Instances: w.instances, Probe: w, Observers: []StatusObserver{w}})
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil || status() != string(domain.StatusActive) {
		t.Errorf("the restore: %v, the project is %s", err, status())
	}
	release, claimed, err := svc.claimer().Claim(context.Background(), "proj-a", OperationDeletion)
	if err != nil || !claimed {
		t.Fatalf("a delete after the restore: %v, %v", claimed, err)
	}
	release()
	return w.calls
}

// A delete in the middle of a restore is refused as busy, which a customer reads as 409 (TestWriteDeprovisionErrorStatuses,
// "already running"), and the restore goes on to its end as if nobody had asked.
func TestADeleteDuringARestoreIsRefusedAndTheRestoreGoesOn(t *testing.T) {
	asked := 0
	beside := restoredBeside(t, func(svc *ProvisioningService, status func() string) {
		asked++
		before := status()
		_, scheduled := svc.ScheduleDeletion(context.Background(), "proj-a", DeprovisionOptions{})
		if now := svc.DeprovisionWithOptions(context.Background(), "proj-a", DeprovisionOptions{}); !errors.Is(scheduled, ErrProjectOperationRunning) || !errors.Is(now, ErrProjectOperationRunning) {
			t.Errorf("during the restore, a delete: %v, delete now: %v", scheduled, now)
		}
		if got := status(); got != before {
			t.Errorf("the refused delete left the project %s, it was %s", got, before)
		}
	})
	if asked != 3 {
		t.Errorf("the deletes came %d times, not 3", asked)
	}
	if alone := restoredBeside(t, func(*ProvisioningService, func() string) {}); !slices.Equal(beside, alone) {
		t.Errorf("the restore did\n%v\nand alone\n%v", beside, alone)
	}
}
