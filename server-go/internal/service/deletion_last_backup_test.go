package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1260: a customer can always delete a database whose last backup cannot be made.

// unmakeableBackups files a new backup each time; each ends as outcome says.
type unmakeableBackups struct {
	outcome    string
	triggers   int
	triggerErr error
	newest     string
}

func (b *unmakeableBackups) BackupsConfigured(string) (bool, error) { return true, nil }

func (b *unmakeableBackups) TriggerManualBackup(context.Context, string) (map[string]interface{}, error) {
	b.triggers++
	if b.triggerErr != nil {
		return nil, b.triggerErr
	}
	return map[string]interface{}{"id": fmt.Sprintf("bk-%d", b.triggers)}, nil
}

func (b *unmakeableBackups) LatestBackupID(context.Context, string) (string, error) {
	return fmt.Sprintf("bk-%d", b.triggers), nil
}

func (b *unmakeableBackups) BackupStatus(context.Context, string, string) (string, error) {
	return b.outcome, nil
}

func (b *unmakeableBackups) NewestCompletedBackup(context.Context, string) (string, error) {
	return b.newest, nil
}

func newUnmakeableBackupLab(t *testing.T, backups *unmakeableBackups) (*ProvisioningService, *storage.FileSystemStore) {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	mock.SetupPostgreSQLMock(graceProject, "org1-"+graceProject, 1)
	pauses := NewPauseService(PauseServiceConfig{
		Instances: store,
		Pausers:   map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: &fakePauser{}},
		Backups:   backups,
		Poller:    provisioner.Poller{Interval: time.Second, Timeout: 5 * time.Second, Now: stepClock(), After: instantAfter},
	})
	pauses.SetBackgroundRunner(func(run func()) { run() })
	svc.SetDeletionPauser(pauses)
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	saveActiveProject(t, svc, graceProject)
	return svc, store
}

func requireStatus(t *testing.T, store *storage.FileSystemStore, want domain.ProvisioningStage) *domain.DatabaseInstance {
	t.Helper()
	row, err := store.FindByProjectID(graceProject)
	if err != nil || row == nil || row.Status != string(want) {
		t.Fatalf("row = %+v err %v, want %s", row, err, want)
	}
	return row
}

func TestEveryDeleteTriesANewLastBackup(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, _ := newUnmakeableBackupLab(t, backups)

	for want := 1; want <= 2; want++ {
		if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err == nil {
			t.Fatal("deleted without its last backup")
		}
		if backups.triggers != want {
			t.Fatalf("backups started = %d, want %d", backups.triggers, want)
		}
	}
	backups.outcome = backupStatusCompleted
	if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("delete once a backup works: %v", err)
	}
}

func TestDeletingTheBackupsTooGoesOnWithoutOneThatFails(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, store := newUnmakeableBackupLab(t, backups)
	purge := true

	if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &purge}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	row := requireStatus(t, store, domain.StatusPendingDeletion)
	if backups.triggers != 1 || !row.DeletionDeleteBackups || row.FailureReason != "" {
		t.Fatalf("backups started %d, deleteBackups %t, says %q", backups.triggers, row.DeletionDeleteBackups, row.FailureReason)
	}
}

// Delete with the backups, no last backup could be made, then keep them after all: the answer must say there is
// no last one, and cancelling gets everything back.
func TestKeepingTheBackupsAfterAllSaysThereIsNoLastOne(t *testing.T) {
	for name, tc := range map[string]struct{ newest, says string }{
		"an older backup": {"2026-12-24T03:00:05Z", "Your newest backup is from 2026-12-24 03:00 UTC."},
		"no backup":       {"", "There is no backup of this database."},
	} {
		t.Run(name, func(t *testing.T) {
			backups := &unmakeableBackups{outcome: backupStatusFailed, newest: tc.newest}
			svc, store := newUnmakeableBackupLab(t, backups)
			purge := true
			if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &purge}); err != nil {
				t.Fatalf("delete: %v", err)
			}

			requireToldThereIsNoLastBackup(t, svc, store, tc.says)
		})
	}
}

func TestKeepingTheBackupsAfterAGoodLastOneSaysNothing(t *testing.T) {
	svc, store := newUnmakeableBackupLab(t, &unmakeableBackups{outcome: backupStatusCompleted})
	purge, keep := true, false
	for _, choice := range []*bool{&purge, &keep} {
		if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: choice}); err != nil {
			t.Fatalf("delete: %v", err)
		}
	}
	if row := requireStatus(t, store, domain.StatusPendingDeletion); row.FailureReason != "" {
		t.Fatalf("says %q though the last backup was made", row.FailureReason)
	}
}

func TestAFailedLastBackupSaysTheNewestOneAndLetsTheCustomerDecide(t *testing.T) {
	for name, tc := range map[string]struct {
		newest, says string
		triggerErr   error
	}{
		"an older backup":     {newest: "2026-12-24T03:00:05Z", says: "Your newest backup is from 2026-12-24 03:00 UTC."},
		"no backup":           {says: "There is no earlier backup of this database."},
		"one cannot be begun": {says: "There is no earlier backup of this database.", triggerErr: errClusterCut},
	} {
		t.Run(name, func(t *testing.T) {
			backups := &unmakeableBackups{outcome: backupStatusFailed, newest: tc.newest, triggerErr: tc.triggerErr}
			svc, store := newUnmakeableBackupLab(t, backups)

			_, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})

			var failed *LastBackupError
			if !errors.As(err, &failed) || !errors.Is(err, ErrPauseBackupNotCompleted) {
				t.Fatalf("err = %v, want the last backup named", err)
			}
			row := requireStatus(t, store, domain.StatusActive)
			if row.FailureReason != failed.Error() || !strings.Contains(failed.Error(), tc.says) {
				t.Fatalf("says %q / %q, want %q", row.FailureReason, failed.Error(), tc.says)
			}

			requireDeletedWithoutABackup(t, svc, store, backups)
		})
	}
}

func requireDeletedWithoutABackup(t *testing.T, svc *ProvisioningService, store *storage.FileSystemStore, backups *unmakeableBackups) {
	t.Helper()
	before, keep := backups.triggers, false
	if _, err := svc.ScheduleDeletion(context.Background(), graceProject,
		DeprovisionOptions{DeleteBackups: &keep, WithoutLastBackup: true}); err != nil {
		t.Fatalf("delete without a last backup: %v", err)
	}
	row := requireStatus(t, store, domain.StatusPendingDeletion)
	if backups.triggers != before || row.DeletionDeleteBackups {
		t.Fatalf("backups started %d -> %d, deleteBackups %t", before, backups.triggers, row.DeletionDeleteBackups)
	}
}

// Only the wait ran out: the backup still runs, so it is not called failed, no other way out is offered,
// and the deletion goes on with that backup once it is done.
func TestABackupStillRunningIsNotCalledFailed(t *testing.T) {
	backups := &unmakeableBackups{outcome: "IN_PROGRESS"}
	svc, store := newUnmakeableBackupLab(t, backups)

	_, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})

	var failed *LastBackupError
	if !errors.Is(err, ErrDeletionContinues) || errors.As(err, &failed) {
		t.Fatalf("err = %v, want the deletion to go on", err)
	}
	row := requireStatus(t, store, domain.StatusPausing)
	if row.FailureReason != DeletionWaitsForBackup {
		t.Fatalf("says %q", row.FailureReason)
	}
	backups.outcome = backupStatusCompleted
	pauses := svc.deletionPauser.(*PauseService)
	if err := pauses.PauseStuck(context.Background(), graceProject, PauseReasonDeletion, func() error { return nil }); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	svc.RunDueDeletions(context.Background())
	requireStatus(t, store, domain.StatusPendingDeletion)
	if backups.triggers != 1 {
		t.Fatalf("backups started = %d, want the running one kept", backups.triggers)
	}
}

// The choice to go without a last backup holds when a later step fails and the platform finishes the deletion.
func TestTheChoiceToGoWithoutALastBackupSurvivesARetry(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, store := newUnmakeableBackupLab(t, backups)
	pauses := svc.deletionPauser.(*PauseService)
	pauser := pauses.pausers[domain.ModeK8s].(*fakePauser)
	pauser.pauseErr = errClusterCut

	_, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{WithoutLastBackup: true})
	if !errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("err = %v, want the deletion to go on", err)
	}

	pauser.pauseErr = nil
	if err := pauses.PauseStuck(context.Background(), graceProject, PauseReasonDeletion, func() error { return nil }); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	svc.RunDueDeletions(context.Background())
	requireStatus(t, store, domain.StatusPendingDeletion)
	if backups.triggers != 0 {
		t.Fatalf("backups started = %d, want none", backups.triggers)
	}
}

// requireToldThereIsNoLastBackup keeps the backups after all, reads the answer and cancels.
func requireToldThereIsNoLastBackup(t *testing.T, svc *ProvisioningService, store *storage.FileSystemStore, says string) {
	t.Helper()
	keep := false
	answered, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep})
	if err != nil {
		t.Fatalf("keep the backups: %v", err)
	}
	row := requireStatus(t, store, domain.StatusPendingDeletion)
	for _, part := range []string{"no last backup", says, "cancel the deletion"} {
		if !strings.Contains(answered.FailureReason, part) || row.FailureReason != answered.FailureReason {
			t.Fatalf("answer %q, row %q, want %q", answered.FailureReason, row.FailureReason, part)
		}
	}
	if err := svc.CancelDeletion(context.Background(), graceProject); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if row := requireStatus(t, store, domain.StatusPaused); row.FailureReason != "" {
		t.Fatalf("still says %q after the cancel", row.FailureReason)
	}
}
