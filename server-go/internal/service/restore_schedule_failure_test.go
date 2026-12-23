package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1166: a single-host restore files the copy's row and then schedules its backups. The removal of the row
// is registered before the schedule step, so a failure there leaves no RESTORING row behind.

func singleHostCopy(projectID string) *domain.DatabaseInstance {
	enabled := true
	port := 5432
	inst := &domain.DatabaseInstance{
		ProjectID: projectID, OrgID: "org1", DBType: domain.PostgreSQL, Tier: domain.Free,
		DeploymentMode: domain.ModeDocker, Namespace: "excalibase-" + projectID + "-pg", Host: "h", Port: &port,
		DatabaseName: "app", Username: "u", Password: "p", BackupEnabled: &enabled, RestoredFromProjectID: "proj-src",
	}
	domain.BackfillInfra(inst)
	return inst
}

// restoreCopy registers the copy the way a restore does, and compensates a failure the way a restore does.
func restoreCopy(svc *ProvisioningService, inst *domain.DatabaseInstance) error {
	ctx := context.Background()
	pc := provisioner.NewProvisionContext(nil, nil)
	err := registerVerifiedProject(ctx, pc, svc, svc.store, probeOK{}, inst, RegistrationOptions{})
	if err == nil {
		return nil
	}
	_ = failRestore(ctx, pc, svc.store, inst.Clone(), err)
	return err
}

// halfSchedules saves the schedule and then fails, as a scheduler whose due-work write failed does.
type halfSchedules struct{ *recordingSchedules }

func (h halfSchedules) Register(ctx context.Context, sched *domain.BackupSchedule) error {
	_ = h.recordingSchedules.Register(ctx, sched)
	return errors.New("arm due backup: store down")
}

func TestARestoreWhoseScheduleFailsLeavesNoRowAndNoSchedule(t *testing.T) {
	failing := newRecordingSchedules()
	failing.fail = errors.New("store down")
	half := halfSchedules{newRecordingSchedules()}
	for name, schedules := range map[string]struct {
		given BackupSchedules
		kept  *recordingSchedules
	}{"nothing saved": {failing, failing}, "saved, then failed": {half, half.recordingSchedules}} {
		t.Run(name, func(t *testing.T) {
			svc, store, _ := setupProvisioningTest(t)
			svc.SetBackupSchedules(schedules.given)

			err := restoreCopy(svc, singleHostCopy("proj-copy"))

			row, _ := store.FindByProjectID("proj-copy")
			if err == nil || row != nil || len(schedules.kept.registered) != 0 {
				t.Fatalf("err=%v row=%+v schedules=%v", err, row, schedules.kept.registered)
			}
		})
	}
}

// stuckSchedules can neither register nor unregister: the platform database is away.
type stuckSchedules struct{ *recordingSchedules }

func (stuckSchedules) Register(context.Context, *domain.BackupSchedule) error {
	return errors.New("register: store down")
}

func (stuckSchedules) Unregister(context.Context, string) error {
	return errors.New("unregister: store down")
}

// The failed register is what the restore reports, and the row goes all the same.
func TestARestoreWhoseScheduleCannotBeStoppedEitherStillRemovesItsRow(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	svc.SetBackupSchedules(stuckSchedules{newRecordingSchedules()})

	err := restoreCopy(svc, singleHostCopy("proj-copy"))

	row, _ := store.FindByProjectID("proj-copy")
	if err == nil || !strings.Contains(err.Error(), "register: store down") || row != nil {
		t.Fatalf("err=%v row=%+v", err, row)
	}
}

// The row is removed only when this restore wrote it.
func TestARestoreRefusedATakenIDLeavesThatProjectAlone(t *testing.T) {
	svc, store, _ := setupProvisioningTest(t)
	victim := victimProject()
	if err := store.Create(victim); err != nil {
		t.Fatalf("seed victim: %v", err)
	}
	svc.SetBackupSchedules(newRecordingSchedules())

	err := restoreCopy(svc, singleHostCopy(victim.ProjectID))

	row, _ := store.FindByProjectID(victim.ProjectID)
	if !errors.Is(err, storage.ErrProjectExists) || row == nil {
		t.Fatalf("err=%v row=%+v", err, row)
	}
}

// dyingSchedules is a process that stops inside the schedule step.
type dyingSchedules struct {
	*recordingSchedules
	reached chan struct{}
}

func (d dyingSchedules) Register(context.Context, *domain.BackupSchedule) error {
	close(d.reached)
	select {}
}

func TestARestoreStoppedAtItsScheduleIsRemovedByTheNextPod(t *testing.T) {
	svc, store, _ := setupSingleHostMySQL(t)
	dying := dyingSchedules{newRecordingSchedules(), make(chan struct{})}
	svc.SetBackupSchedules(dying)
	go func() { _ = restoreCopy(svc, singleHostCopy("proj-copy")) }()
	<-dying.reached
	next := NewProvisioningService(store, svc.factory, nil)
	next.SetOrgStore(svc.orgStore)
	next.SetVault(svc.vault)
	next.SetDockerClient(svc.dockerClient)
	next.SetBackupSchedules(newRecordingSchedules())

	served, err := next.SettleAbandonedRestore(context.Background(),
		domain.RestoreJob{ID: "job1", SourceProjectID: "proj-src", NewProjectID: "proj-copy"})

	row, _ := store.FindByProjectID("proj-copy")
	if err != nil || served || row != nil {
		t.Fatalf("served=%v err=%v row=%+v", served, err, row)
	}
}
