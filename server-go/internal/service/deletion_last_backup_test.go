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
		"no backup":       {"", "No completed backup of this database is listed."},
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
		"no backup":           {says: "No completed backup of this database is listed."},
		"one cannot be begun": {says: "No completed backup of this database is listed.", triggerErr: errClusterCut},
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
	if row.DeletionScheduledAt == nil {
		t.Fatal("the deletion that goes on is no longer recorded")
	}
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

// The last backup failed, then the stop did too: the database may be stopped or stopping. A second delete that
// keeps the backups must not show the project as running when its backup fails against that database.
func TestAHalfStoppedProjectIsNotShownAsRunning(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, store := newUnmakeableBackupLab(t, backups)
	pauses := svc.deletionPauser.(*PauseService)
	pauser := pauses.pausers[domain.ModeK8s].(*fakePauser)
	// Not yet observed stopped: the pods of a stop that failed may still be going.
	pauser.pauseErr, pauser.notStopped = errClusterCut, true
	purge, keep := true, false
	if _, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &purge}); !errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("err = %v, want the deletion to go on", err)
	}

	_, err := svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep})

	var failed *LastBackupError
	if !errors.As(err, &failed) || errors.Is(err, ErrDeletionContinues) || !strings.Contains(failed.Error(), "Resume the project") {
		t.Fatalf("err = %v, want the customer asked to decide", err)
	}
	requireStatus(t, store, domain.StatusPausing)

	pauser.pauseErr = nil
	if _, err := svc.ScheduleDeletion(context.Background(), graceProject,
		DeprovisionOptions{DeleteBackups: &keep, WithoutLastBackup: true}); err != nil {
		t.Fatalf("delete without a last backup: %v", err)
	}
	requireStatus(t, store, domain.StatusPendingDeletion)
}

// A retried stop whose database is observed stopped never goes back to running, whatever step it recorded.
func TestARetryOverAStoppedDatabaseIsNotShownAsRunning(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, store := newUnmakeableBackupLab(t, backups)
	pauses := svc.deletionPauser.(*PauseService)
	row := requireStatus(t, store, domain.StatusActive)
	row.Status, row.PauseReason, row.CurrentStep = string(domain.StatusPausing), PauseReasonDeletion, pauseStepStopReplication
	if err := store.Update(row); err != nil {
		t.Fatal(err)
	}

	_ = pauses.PauseStuck(context.Background(), graceProject, PauseReasonDeletion, func() error { return nil })

	requireStatus(t, store, domain.StatusPausing)
}

// The words say to resume, so a resume has to act, though the database still reads as up.
func TestResumeActsWhereThePauseSaysToResume(t *testing.T) {
	for _, step := range []string{pauseStepStopWorkload, pauseStepWithdrawEndpoint, pauseStepRestoreReplication} {
		t.Run(step, func(t *testing.T) {
			svc, store := newUnmakeableBackupLab(t, &unmakeableBackups{outcome: backupStatusFailed})
			pauses := svc.deletionPauser.(*PauseService)
			pauser := pauses.pausers[domain.ModeK8s].(*fakePauser)
			pauser.notStopped = true
			row := requireStatus(t, store, domain.StatusActive)
			row.Status, row.PauseReason, row.CurrentStep = string(domain.StatusPausing), domain.PauseReasonManual, step
			row.FailureReason = pauseStoppedNoBackup
			if err := store.Update(row); err != nil {
				t.Fatal(err)
			}

			if err := pauses.Resume(context.Background(), graceProject); err != nil {
				t.Fatalf("resume: %v", err)
			}

			requireStatus(t, store, domain.StatusActive)
			if pauser.resumeCalls != 1 {
				t.Fatalf("the database was asked to start %d times, want once", pauser.resumeCalls)
			}
		})
	}
}

// Told that the project was not deleted and that they decide, nothing goes on by itself: the request is dropped,
// and a backup that works later neither stops the database nor schedules the deletion.
func TestADeletionLeftToTheCustomerDoesNotGoOn(t *testing.T) {
	backups := &unmakeableBackups{outcome: backupStatusFailed}
	svc, store := newUnmakeableBackupLab(t, backups)
	pauses := svc.deletionPauser.(*PauseService)
	pauser := pauses.pausers[domain.ModeK8s].(*fakePauser)
	pauser.pauseErr, pauser.notStopped = errClusterCut, true
	purge, keep := true, false
	_, _ = svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &purge})
	pauser.pauseErr = nil
	_, _ = svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &keep})
	row := requireStatus(t, store, domain.StatusPausing)
	if row.DeletionScheduledAt != nil || row.DeletionDeleteBackups || row.PauseReason == PauseReasonDeletion {
		t.Fatalf("the request is still recorded: %v %t %q", row.DeletionScheduledAt, row.DeletionDeleteBackups, row.PauseReason)
	}

	backups.outcome = backupStatusCompleted
	before := backups.triggers
	scheduler := NewIdlePauseScheduler(IdlePauseSchedulerConfig{Instances: store, Pauser: pauses, Resumer: pauses,
		Activity: &fakeActivityStore{}, Tiers: tierResolverForTest, Notifier: &fakeIdleNotifier{}, Audit: &fakeAuditWriter{},
		Lock: &fakeLeaderLock{}, Now: func() time.Time { return time.Now().Add(48 * time.Hour) }})
	if _, err := scheduler.RunOnce(context.Background()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	svc.RunDueDeletions(context.Background())
	requireStatus(t, store, domain.StatusPausing)
	if backups.triggers != before {
		t.Fatalf("the platform started %d more backups by itself", backups.triggers-before)
	}
	if err := pauses.Resume(context.Background(), graceProject); err != nil {
		t.Fatalf("resume: %v", err)
	}
	requireStatus(t, store, domain.StatusActive)
}

// The stop is on the row before the database is asked, so a restart of ours in the middle is recognised.
func TestTheStopIsRecordedBeforeItIsAsked(t *testing.T) {
	svc, store := newUnmakeableBackupLab(t, &unmakeableBackups{outcome: backupStatusCompleted})
	pauses := svc.deletionPauser.(*PauseService)
	seen := ""
	pauses.pausers[domain.ModeK8s].(*fakePauser).onPause = func() {
		seen = requireStatus(t, store, domain.StatusPausing).CurrentStep
	}
	if err := pauses.Pause(context.Background(), graceProject, domain.PauseReasonManual); err != nil {
		t.Fatal(err)
	}
	if seen != pauseStepStopWorkload {
		t.Fatalf("the row said %q while the database was asked to stop", seen)
	}
}
