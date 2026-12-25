package service

import (
	"context"
	"errors"
	"strings"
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

// halted leaves a deletion recorded and its project paused but not scheduled.
func halted(t *testing.T) *goesOnLab {
	t.Helper()
	l := newGoesOnLab(t)
	l.svc.store = failingScheduleStore{FileSystemStore: l.store, failed: new(bool)}
	deleteBackups := true
	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &deleteBackups})
	if row := l.row(t); row.Status != string(domain.StatusPaused) || !deletionRecorded(row) {
		t.Fatalf("row = %s recorded %t", row.Status, deletionRecorded(row))
	}
	return l
}

// waysToPauseAgain is what may pause a resumed project before the sweep reaches the row it listed.
func waysToPauseAgain() map[string]func(t *testing.T, l *goesOnLab) {
	return map[string]func(t *testing.T, l *goesOnLab){
		"a manual pause": func(t *testing.T, l *goesOnLab) {
			if err := l.pauses.Pause(context.Background(), graceProject, domain.PauseReasonManual); err != nil {
				t.Fatal(err)
			}
		},
		"an idle pause": func(t *testing.T, l *goesOnLab) {
			if err := l.pauses.PauseIdle(context.Background(), graceProject, domain.PauseReasonIdle, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
		},
		"a plan change and a pause": func(t *testing.T, l *goesOnLab) {
			row := l.row(t)
			row.Tier = domain.Standard
			if err := l.store.Update(row); err != nil {
				t.Fatal(err)
			}
			if err := l.pauses.Pause(context.Background(), graceProject, domain.PauseReasonManual); err != nil {
				t.Fatal(err)
			}
		},
		"left running": func(*testing.T, *goesOnLab) {},
	}
}

// The sweep lists once; the customer resumes, and the project is paused again for another reason, before its turn.
func TestAKeptProjectPausedAgainBeforeItsTurnIsNeverScheduled(t *testing.T) {
	for name, pauseAgain := range waysToPauseAgain() {
		t.Run(name, func(t *testing.T) {
			l := halted(t)
			listed := l.row(t).Clone()
			if err := l.pauses.Resume(context.Background(), graceProject); err != nil {
				t.Fatal(err)
			}
			if row := l.row(t); row.DeletionScheduledAt != nil || row.DeletionDeleteBackups {
				t.Fatalf("a resume left the deletion recorded: %v %t", row.DeletionScheduledAt, row.DeletionDeleteBackups)
			}
			pauseAgain(t, l)
			want := l.row(t).Status

			l.svc.scheduleRecordedDeletions(context.Background(), []*domain.DatabaseInstance{listed})

			if got := l.row(t).Status; got != want {
				t.Fatalf("row = %s, want %s", got, want)
			}
		})
	}
}

func TestTheSweepTakesTheBackupChoiceFromTheRowAsItIsNow(t *testing.T) {
	l := halted(t)
	listed := l.row(t).Clone()
	row := l.row(t)
	row.DeletionDeleteBackups = false
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}

	l.svc.scheduleRecordedDeletions(context.Background(), []*domain.DatabaseInstance{listed})

	l.requireScheduled(t, false)
}

func TestAProtectedProjectIsNotScheduledBySweep(t *testing.T) {
	l := halted(t)
	row := l.row(t)
	on := true
	row.DeletionProtection = &on
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}

	l.svc.RunDueDeletions(context.Background())

	if got := l.row(t).Status; got != string(domain.StatusPaused) {
		t.Fatalf("row = %s, want PAUSED", got)
	}
}

func TestSchedulingAScheduledProjectChangesNothing(t *testing.T) {
	l := halted(t)
	l.svc.RunDueDeletions(context.Background())
	due := *l.row(t).DeletionDueAt

	got, err := l.svc.markPendingDeletion(context.Background(), graceProject, DeprovisionOptions{})

	if err != nil || got == nil || !got.DeletionDueAt.Equal(due) || !l.row(t).DeletionDueAt.Equal(due) {
		t.Fatalf("got %+v err %v, want the schedule left as it was", got, err)
	}
}

// keptServing records the sites and function runtime brought back.
type keptServing struct {
	fakeSiteRouter
	stops, restarts int
	stopErr         error
	resumed, forgot int
	order           []string
}

func (k *keptServing) MarkAppsForDeletion(context.Context, string) error {
	k.order = append(k.order, "mark")
	return nil
}

func (k *keptServing) ResumeAppsStoppedForDeletion(context.Context, string) error {
	k.resumed++
	return nil
}
func (k *keptServing) ForgetAppsStoppedForDeletion(context.Context, string) error {
	k.forgot++
	return nil
}

func (k *keptServing) StopProjectWorkloads(context.Context, string) error {
	k.stops++
	k.order = append(k.order, "stop")
	return k.stopErr
}
func (k *keptServing) RestartFunctionRuntime(context.Context, string) error {
	k.restarts++
	return nil
}

type fakeSiteRouter struct{ routed int }

func (f *fakeSiteRouter) UnrouteProjectSites(context.Context, string) error { return nil }
func (f *fakeSiteRouter) RouteProjectSites(context.Context, string) error   { f.routed++; return nil }

func servingLab(t *testing.T) (*goesOnLab, *keptServing) {
	t.Helper()
	l := newGoesOnLab(t)
	kept := &keptServing{}
	l.svc.SetProjectWorkloadStopper(kept)
	l.svc.SetSiteRouter(kept)
	return l, kept
}

func (k *keptServing) requireBack(t *testing.T) {
	t.Helper()
	if k.routed != 1 || k.restarts != 1 || k.resumed != 1 || k.forgot != 0 {
		t.Fatalf("sites routed %d times, function runtime restarted %d, apps started %d, forgotten %d, want 1, 1, 1, 0",
			k.routed, k.restarts, k.resumed, k.forgot)
	}
}

func TestADeletionRefusedByItsBackupBringsSitesAndFunctionsBack(t *testing.T) {
	l, kept := servingLab(t)
	l.pauses.backups = &fakeBackupTrigger{err: errClusterCut}

	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})

	kept.requireBack(t)
	if len(kept.order) < 2 || kept.order[0] != "mark" || kept.order[1] != "stop" {
		t.Fatalf("order = %v, want the running apps recorded before anything stops", kept.order)
	}
	row := l.row(t)
	if !strings.HasPrefix(row.FailureReason, lastBackupFailedStart) || row.DeletionScheduledAt != nil {
		t.Fatalf("row says %q, recorded %v", row.FailureReason, row.DeletionScheduledAt)
	}
}

// A retry by the pause sweep that fails its backup drops the deletion too.
func TestADeletionDroppedByThePauseSweepBringsSitesAndFunctionsBack(t *testing.T) {
	l, kept := servingLab(t)
	// The try before it failed ahead of the database's stop, so the database is still up.
	l.pauser.stopErr, l.pauser.notStopped = errClusterCut, true
	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	row := l.row(t)
	row.PauseBackupID, row.PauseBackupAt = "", nil
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}
	l.pauses.backups = &fakeBackupTrigger{err: errClusterCut}

	_ = l.pauses.PauseStuck(context.Background(), graceProject, PauseReasonDeletion, func() error { return nil })

	kept.requireBack(t)
	if got := l.row(t); got.Status != "ACTIVE" || !strings.HasPrefix(got.FailureReason, lastBackupFailedStart) {
		t.Fatalf("row = %s %q", got.Status, got.FailureReason)
	}
}

// Resume while the stop is unfinished keeps the project: it used to answer done and do nothing.
func TestAResumeWhileTheStopIsUnfinishedKeepsTheProject(t *testing.T) {
	l, kept := servingLab(t)
	l.pauser.pauseErr = errClusterCut
	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	l.pauser.notStopped = true

	if err := l.pauses.Resume(context.Background(), graceProject); err != nil {
		t.Fatal(err)
	}

	if row := l.row(t); row.Status != "ACTIVE" || row.PauseReason != "" || row.DeletionScheduledAt != nil || l.pauser.resumeCalls != 1 {
		t.Fatalf("row = %s %q %v, resumes %d", row.Status, row.PauseReason, row.DeletionScheduledAt, l.pauser.resumeCalls)
	}
	kept.requireBack(t)
}

func TestADeletionWhoseAppsDoNotStopBringsSitesAndFunctionsBack(t *testing.T) {
	for name, noDatabase := range map[string]bool{"with a database": false, "without one": true} {
		t.Run(name, func(t *testing.T) {
			l, kept := servingLab(t)
			kept.stopErr = errClusterCut
			id := graceProject
			if noDatabase {
				id = "bare"
				if err := l.store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org1", Status: "ACTIVE", NoDatabase: true}); err != nil {
					t.Fatal(err)
				}
			}

			_, err := l.svc.ScheduleDeletion(context.Background(), id, DeprovisionOptions{})

			if err == nil || errors.Is(err, ErrDeletionContinues) {
				t.Fatalf("err = %v, want a refused deletion", err)
			}
			kept.requireBack(t)
		})
	}
}

// The stop is the pause sweep's to finish: the deletion sweep does not write a PAUSING row, whose age is what
// gets it retried. And an ended sweep schedules nothing.
func TestTheDeletionSweepLeavesAnUnfinishedStopAndAnEndedSweepSchedulesNothing(t *testing.T) {
	l := newGoesOnLab(t)
	l.pauser.pauseErr = errClusterCut
	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})
	before := l.row(t).Clone()

	l.svc.RunDueDeletions(context.Background())

	if after := l.row(t); after.Status != string(domain.StatusPausing) || !after.UpdatedAt.Equal(before.UpdatedAt.Time) {
		t.Fatalf("row = %s updated %v, want it left as it was", after.Status, after.UpdatedAt)
	}

	stopped := halted(t)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	stopped.svc.scheduleRecordedDeletions(ended, []*domain.DatabaseInstance{stopped.row(t)})
	if got := stopped.row(t).Status; got != string(domain.StatusPaused) {
		t.Fatalf("row = %s, want PAUSED", got)
	}
}

// A deletion whose apps did not stop leaves nothing recorded: a later stop for another reason, or one named
// "deletion", must not schedule it with the backup choice of the request that was refused.
func TestARefusedDeletionLeavesNothingRecorded(t *testing.T) {
	for _, status := range []string{"ACTIVE", "PAUSED"} {
		t.Run(status, func(t *testing.T) {
			l, kept := servingLab(t)
			kept.stopErr = errClusterCut
			row := l.row(t)
			row.Status = status
			if err := l.store.Update(row); err != nil {
				t.Fatal(err)
			}
			deleteBackups := true

			_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{DeleteBackups: &deleteBackups})

			got := l.row(t)
			if err == nil || got.Status != status || got.DeletionScheduledAt != nil || got.DeletionDeleteBackups {
				t.Fatalf("err %v, row = %s recorded %v %t", err, got.Status, got.DeletionScheduledAt, got.DeletionDeleteBackups)
			}
		})
	}
}

func TestAnOpenUpgradeThatDoesNotStopForDeletionIsServedAgain(t *testing.T) {
	l, kept := servingLab(t)
	l.svc.SetDeletionPauser(&stoppingPauser{store: l.store, err: errClusterCut})
	row := l.row(t)
	row.Status, row.CurrentStep = string(domain.StatusUpgrading), domain.MajorUpgradeStepWaiting
	if err := l.store.Update(row); err != nil {
		t.Fatal(err)
	}

	_, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})

	if got := l.row(t); err == nil || got.PauseReason != "" || got.DeletionScheduledAt != nil {
		t.Fatalf("err %v, row = %q %v", err, got.PauseReason, got.DeletionScheduledAt)
	}
	kept.requireBack(t)
}

// A pause by hand would take the place of the deletion's and drop it without a word, so it is refused.
func TestAPauseByHandIsRefusedWhileADeletionIsStopping(t *testing.T) {
	l := newGoesOnLab(t)
	l.pauser.pauseErr = errClusterCut
	_, _ = l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{})

	err := l.pauses.Pause(context.Background(), graceProject, domain.PauseReasonManual)
	_, startErr := l.pauses.StartPause(context.Background(), graceProject, domain.PauseReasonManual, nil)

	if !errors.Is(err, ErrDeletionUnderWay) || !errors.Is(startErr, ErrDeletionUnderWay) {
		t.Fatalf("pause = %v, start = %v", err, startErr)
	}
	if got := l.row(t); !deletionRecorded(got) || got.Status != string(domain.StatusPausing) {
		t.Fatalf("row = %s %q %v", got.Status, got.PauseReason, got.DeletionScheduledAt)
	}
}

func TestAScheduledDeletionKeepsItsAppsPaused(t *testing.T) {
	l, kept := servingLab(t)

	if _, err := l.svc.ScheduleDeletion(context.Background(), graceProject, DeprovisionOptions{}); err != nil {
		t.Fatalf("ScheduleDeletion: %v", err)
	}

	if kept.resumed != 0 || kept.forgot != 1 {
		t.Fatalf("apps started %d times, record dropped %d times, want 0 and 1", kept.resumed, kept.forgot)
	}
}
