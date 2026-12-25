package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1260: an account deletion has nobody left to ask, so a last backup that cannot be made does not hold it.

type deletingAccounts struct{ deleting bool }

func (a deletingAccounts) AccountBeingDeleted(context.Context, string) (bool, error) {
	return a.deleting, nil
}

func newAccountGoesLab(t *testing.T, backups *unmakeableBackups) (*ProvisioningService, *PauseService, func(domain.ProvisioningStage) *domain.DatabaseInstance) {
	t.Helper()
	svc, store := newUnmakeableBackupLab(t, backups)
	pauses := svc.deletionPauser.(*PauseService)
	pauses.SetAccountDeletions(deletingAccounts{deleting: true})
	return svc, pauses, func(want domain.ProvisioningStage) *domain.DatabaseInstance { return requireStatus(t, store, want) }
}

func TestAnAccountDeletionGoesOnWhenTheLastBackupFails(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed, newest: "2026-12-20T01:00:00Z"}
	svc, _, status := newAccountGoesLab(t, backups)

	if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("schedule: %v", err)
	}

	row := status(domain.StatusPendingDeletion)
	if row.DeletionDeleteBackups || backups.triggers != 1 {
		t.Fatalf("deleteBackups %t, backups started %d, want the existing ones kept after one try", row.DeletionDeleteBackups, backups.triggers)
	}
}

func TestAnAccountDeletionWaitsForABackupStillRunning(t *testing.T) {
	backups := &unmakeableBackups{outcome: "running"}
	svc, pauses, status := newAccountGoesLab(t, backups)

	_, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("err = %v, want it to go on by itself", err)
	}
	if said := status(domain.StatusPausing).FailureReason; said != DeletionWaitsForBackup {
		t.Fatalf("says %q", said)
	}

	// The running backup then fails: the platform's own retry goes on, and nothing is left to a customer.
	backups.outcome = backupStatusFailed
	err = pauses.PauseStuck(context.Background(), graceProject, PauseReasonDeletion, func() error { return nil })
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	svc.RunDueDeletions(context.Background())
	status(domain.StatusPendingDeletion)
}

// A project an earlier delete left to the customer, and possibly stopped, goes with the account all the same.
func TestAProjectLeftToTheCustomerGoesWithTheirAccount(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, pauses, status := newAccountGoesLab(t, backups)
	pauses.SetAccountDeletions(deletingAccounts{})
	pauser := pauses.pausers[domain.ModeK8s].(*fakePauser)
	pauser.pauseErr, pauser.notStopped = errClusterCut, true
	purge, keep := true, false
	_, _ = svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &purge})
	pauser.pauseErr = nil
	_, _ = svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep})
	if row := status(domain.StatusPausing); row.PauseReason != pauseReasonLeftToCustomer {
		t.Fatalf("not left to the customer: %q", row.PauseReason)
	}

	pauses.SetAccountDeletions(deletingAccounts{deleting: true})
	if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("schedule: %v", err)
	}
	status(domain.StatusPendingDeletion)

	svc.deletionNow = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	if got := svc.RunDueDeletions(context.Background()); len(got.Deleted) != 1 {
		t.Fatalf("deleted = %v", got.Deleted)
	}
}
