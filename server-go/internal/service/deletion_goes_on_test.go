package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1212: a DELETE that hits one cluster or platform failure after it recorded the deletion goes on by itself:
// the pause sweep finishes the stop and the deletion sweep then schedules it. The answer says so.

var errClusterCut = errors.New("connection reset by peer")

type goesOnLab struct {
	svc    *ProvisioningService
	store  *storage.FileSystemStore
	pauses *PauseService
	pauser *fakePauser
}

func newGoesOnLab(t *testing.T) *goesOnLab {
	t.Helper()
	svc, store, mock := setupProvisioningTest(t)
	mock.SetupPostgreSQLMock(graceProject, "org1-"+graceProject, 1)
	pauser := &fakePauser{}
	pauses := NewPauseService(PauseServiceConfig{
		Instances: store,
		Pausers:   map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: pauser},
		Backups:   &fakeBackupTrigger{},
	})
	pauses.SetBackgroundRunner(func(run func()) { run() })
	svc.SetDeletionPauser(pauses)
	svc.SetBackupPurger(newTestPurger(newFakeObjectDeleter()))
	saveActiveProject(t, svc, graceProject)
	return &goesOnLab{svc: svc, store: store, pauses: pauses, pauser: pauser}
}

func (l *goesOnLab) row(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	inst, err := l.store.FindByProjectID(graceProject)
	if err != nil || inst == nil {
		t.Fatalf("row: %v", err)
	}
	return inst
}

// sweeps runs what the platform runs by itself once the fault is over.
func (l *goesOnLab) sweeps(t *testing.T) {
	t.Helper()
	l.pauser.pauseErr = nil
	if row := l.row(t); row.Status == string(domain.StatusPausing) {
		if err := l.pauses.PauseStuck(context.Background(), graceProject, row.PauseReason, func() error { return nil }); err != nil {
			t.Fatalf("stuck pause: %v", err)
		}
	}
	l.svc.RunDueDeletions(context.Background())
}

func (l *goesOnLab) requireScheduled(t *testing.T, deleteBackups bool) {
	t.Helper()
	row := l.row(t)
	if row.Status != string(domain.StatusPendingDeletion) || row.DeletionDueAt == nil || row.DeletionDeleteBackups != deleteBackups {
		t.Fatalf("row = %s due %v deleteBackups %t, want it scheduled with deleteBackups %t",
			row.Status, row.DeletionDueAt, row.DeletionDeleteBackups, deleteBackups)
	}
	if left := time.Until(*row.DeletionDueAt); left < DeletionGracePeriod-time.Hour {
		t.Fatalf("due in %s, want the whole grace period", left)
	}
}

func TestADeletionCutAtTheStopGoesOnAndSaysSo(t *testing.T) {
	for name, deleteBackups := range map[string]bool{"backups kept": false, "backups deleted": true} {
		t.Run(name, func(t *testing.T) {
			l := newGoesOnLab(t)
			l.pauser.pauseErr = errClusterCut

			_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &deleteBackups})
			if !errors.Is(err, ErrDeletionContinues) || !errors.Is(err, ErrDeletionStopFailed) {
				t.Fatalf("err = %v, want the deletion to go on", err)
			}
			if reason := l.row(t).FailureReason; reason != errPauseForDeletionRetrying.Error() {
				t.Fatalf("the project says %q", reason)
			}

			l.sweeps(t)
			l.requireScheduled(t, deleteBackups)
		})
	}
}

// failingScheduleStore refuses the write that records the grace period, once.
type failingScheduleStore struct {
	*storage.FileSystemStore
	failed *bool
}

func (s failingScheduleStore) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	if inst.Status == string(domain.StatusPendingDeletion) && !*s.failed {
		*s.failed = true
		return errClusterCut
	}
	return s.FileSystemStore.UpdateIfStatus(inst, expected)
}

func TestADeletionWhoseLastWriteFailsGoesOn(t *testing.T) {
	for name, paused := range map[string]bool{"an active project": false, "a paused project": true} {
		t.Run(name, func(t *testing.T) {
			l := newGoesOnLab(t)
			if paused {
				if err := l.pauses.Pause(context.Background(), graceProject, domain.PauseReasonManual); err != nil {
					t.Fatal(err)
				}
			}
			l.svc.store = failingScheduleStore{FileSystemStore: l.store, failed: new(bool)}

			_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
			if !errors.Is(err, ErrDeletionContinues) {
				t.Fatalf("err = %v, want the deletion to go on", err)
			}

			l.sweeps(t)
			l.requireScheduled(t, false)
		})
	}
}

func TestAResumeTakesTheUnfinishedDeletionBack(t *testing.T) {
	l := newGoesOnLab(t)
	l.svc.store = failingScheduleStore{FileSystemStore: l.store, failed: new(bool)}
	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	if err := l.pauses.Resume(context.Background(), graceProject); err != nil {
		t.Fatal(err)
	}

	l.svc.RunDueDeletions(context.Background())

	if row := l.row(t); row.Status != "ACTIVE" {
		t.Fatalf("row = %s, want the resumed project left alone", row.Status)
	}
}

// A project an earlier version left paused for a deletion was told it was not deleted: it stays.
func TestAProjectPausedForADeletionThatWasNeverRecordedIsLeftAlone(t *testing.T) {
	l := newGoesOnLab(t)
	row := l.row(t)
	row.Status, row.PauseReason = string(domain.StatusPaused), PauseReasonDeletion
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}

	l.svc.RunDueDeletions(context.Background())

	if got := l.row(t).Status; got != string(domain.StatusPaused) {
		t.Fatalf("row = %s, want PAUSED", got)
	}
}

// A backup that fails stops no database and leaves the deletion refused, as before.
func TestADeletionWhoseBackupFailsDoesNotGoOn(t *testing.T) {
	l := newGoesOnLab(t)
	l.pauses.backups = &fakeBackupTrigger{err: errClusterCut}

	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	if !errors.Is(err, ErrDeletionStopFailed) || errors.Is(err, ErrDeletionContinues) {
		t.Fatalf("err = %v, want a refused deletion", err)
	}
	l.svc.RunDueDeletions(context.Background())
	if got := l.row(t).Status; got != "ACTIVE" {
		t.Fatalf("row = %s, want ACTIVE", got)
	}
}
