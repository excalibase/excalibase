package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakePauser implements provisioner.Pauser for tests. Records calls.
type fakePauser struct {
	mu          sync.Mutex
	pauseCalls  int
	resumeCalls int
	pauseErr    error
	resumeErr   error
	notStopped  bool
	stopErr     error
	onPause     func()
}

func (f *fakePauser) WorkloadStopped(context.Context, string, string) (bool, error) {
	return !f.notStopped, nil
}

func (f *fakePauser) StopReplication(_ context.Context, _, _ string) error { return f.stopErr }

func (f *fakePauser) Pause(_ context.Context, _, _ string) error {
	if f.onPause != nil {
		f.onPause()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pauseCalls++
	return f.pauseErr
}
func (f *fakePauser) Resume(_ context.Context, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumeCalls++
	return f.resumeErr
}

// fakeBackupTrigger satisfies the BackupTrigger interface — counts
// calls + simulates success/failure.
type fakeBackupTrigger struct {
	calls int
	err   error
}

func (f *fakeBackupTrigger) BackupsConfigured(string) (bool, error) { return true, nil }

func (f *fakeBackupTrigger) LatestBackupID(context.Context, string) (string, error) {
	return "bk-1", nil
}

func (f *fakeBackupTrigger) BackupStatus(_ context.Context, _, _ string) (string, error) {
	return "COMPLETED", nil
}

func (f *fakeBackupTrigger) TriggerManualBackup(_ context.Context, _ string) (map[string]interface{}, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return map[string]interface{}{"id": "bk-1", "status": "IN_PROGRESS"}, nil
}

func setupPauseTest(t *testing.T) (*PauseService, *storage.FileSystemStore, *fakePauser, *fakeBackupTrigger) {
	t.Helper()
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	pauser := &fakePauser{}
	bk := &fakeBackupTrigger{}
	pausers := map[domain.DeploymentMode]provisioner.Pauser{
		domain.ModeK8s:    pauser,
		domain.ModeDocker: pauser,
	}
	svc := NewPauseService(PauseServiceConfig{
		Instances: store,
		Pausers:   pausers,
		Backups:   bk,
	})
	return svc, store, pauser, bk
}

func TestPauseService_Pause_HappyPath_BackupThenPause(t *testing.T) {
	svc, store, pauser, bk := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: "ACTIVE",
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Namespace: "container-p1",
	})

	if err := svc.Pause(context.Background(), "p1", domain.PauseReasonManual); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if bk.calls != 1 {
		t.Errorf("backup must run before pause: got %d calls", bk.calls)
	}
	if pauser.pauseCalls != 1 {
		t.Errorf("provisioner Pause: got %d, want 1", pauser.pauseCalls)
	}
	got, _ := store.FindByProjectID("p1")
	if got.Status != string(domain.StatusPaused) {
		t.Errorf("status: got %q, want PAUSED", got.Status)
	}
	if got.PauseReason != domain.PauseReasonManual {
		t.Errorf("PauseReason: got %q", got.PauseReason)
	}
}

func TestPauseService_Pause_BackupFails_StaysActive(t *testing.T) {
	svc, store, pauser, bk := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: "ACTIVE",
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Namespace: "container-p1",
	})
	bk.err = errors.New("R2 unreachable")

	err := svc.Pause(context.Background(), "p1", domain.PauseReasonIdle7Days)
	if err == nil {
		t.Fatal("expected error when backup fails")
	}
	if pauser.pauseCalls != 0 {
		t.Errorf("workload must NOT stop when backup fails: got %d Pause calls", pauser.pauseCalls)
	}
	got, _ := store.FindByProjectID("p1")
	if got.Status != "ACTIVE" {
		t.Errorf("project must remain ACTIVE on backup failure, got %q", got.Status)
	}
}

func TestPauseService_Pause_AlreadyPaused_NoOp(t *testing.T) {
	svc, store, pauser, bk := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused),
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Namespace: "container-p1",
		PauseReason: domain.PauseReasonIdle7Days,
	})

	if err := svc.Pause(context.Background(), "p1", domain.PauseReasonManual); err != nil {
		t.Fatalf("Pause should be idempotent: %v", err)
	}
	if bk.calls != 0 {
		t.Errorf("no backup on already-paused: got %d", bk.calls)
	}
	if pauser.pauseCalls != 0 {
		t.Errorf("no provisioner call on already-paused: got %d", pauser.pauseCalls)
	}
}

func TestPauseService_Pause_ModeWithoutPauser_Refused(t *testing.T) {
	svc, store, _, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "unwired-1", OrgID: "o", Status: "ACTIVE",
		DeploymentMode: domain.DeploymentMode("unwired"),
	})

	err := svc.Pause(context.Background(), "unwired-1", domain.PauseReasonManual)
	if err == nil {
		t.Fatal("a mode with no pauser wired must refuse pause, not silently succeed")
	}
	if !errors.Is(err, ErrPauseUnsupported) {
		t.Errorf("expected ErrPauseUnsupported, got %v", err)
	}
}

func TestPauseService_Resume_HappyPath(t *testing.T) {
	svc, store, pauser, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused),
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Namespace: "container-p1",
		PauseReason:  domain.PauseReasonIdle7Days,
		LastActiveAt: &domain.FlexTime{Time: time.Now().Add(-9 * 24 * time.Hour)},
	})

	if err := svc.Resume(context.Background(), "p1"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if pauser.resumeCalls != 1 {
		t.Errorf("provisioner Resume: got %d, want 1", pauser.resumeCalls)
	}
	got, _ := store.FindByProjectID("p1")
	if got.Status != "ACTIVE" {
		t.Errorf("status: got %q, want ACTIVE", got.Status)
	}
	if got.PauseReason != "" {
		t.Errorf("PauseReason should clear on resume, got %q", got.PauseReason)
	}
	if got.LastActiveAt == nil || time.Since(got.LastActiveAt.Time) > 5*time.Second {
		t.Errorf("LastActiveAt must reset to ~now on resume, got %v", got.LastActiveAt)
	}
}

func TestPauseService_Resume_NotPaused_NoOp(t *testing.T) {
	svc, store, pauser, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: "ACTIVE",
		DeploymentMode: domain.ModeDocker,
	})
	if err := svc.Resume(context.Background(), "p1"); err != nil {
		t.Fatalf("Resume on ACTIVE should be idempotent: %v", err)
	}
	if pauser.resumeCalls != 0 {
		t.Errorf("no provisioner call when already ACTIVE: got %d", pauser.resumeCalls)
	}
}

func TestPauseService_Resume_NotFound(t *testing.T) {
	svc, _, _, _ := setupPauseTest(t)
	err := svc.Resume(context.Background(), "missing")
	if err == nil {
		t.Error("expected error for missing project")
	}
}

func TestPauseService_Pause_WorkloadStopFails_RetainsPausing(t *testing.T) {
	// Backup succeeded but provisioner.Pause failed. We don't roll
	// back the backup (nothing to undo) but we DO leave the project
	// in PAUSING so an operator sees a stuck state and can intervene.
	svc, store, pauser, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: "ACTIVE",
		DeploymentMode: domain.ModeDocker, Tier: domain.Free, Namespace: "container-p1",
	})
	pauser.pauseErr = errors.New("docker daemon refused")

	if err := svc.Pause(context.Background(), "p1", domain.PauseReasonManual); err == nil {
		t.Fatal("expected error when provisioner Pause fails")
	}
	got, _ := store.FindByProjectID("p1")
	if got.Status != string(domain.StatusPausing) {
		t.Errorf("expected stuck PAUSING status, got %q", got.Status)
	}
}

// A resume brings the database pods back; with no pod slot they would sit Pending, so it is refused and the project stays paused.
// The pause stopped the database and the watcher, so a resume needs the tier's instances plus the watcher.
func TestPauseService_Resume_RefusedWhenNoPodSlotsAreFree(t *testing.T) {
	svc, store, pauser, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused),
		DeploymentMode: domain.ModeK8s, Tier: domain.Free, Namespace: "o-p1",
	})
	svc.SetPodSlots(&fakePodSource{capacity: nodePods(110, 109)}, nil) // the Free plan needs 2

	if err := svc.Resume(context.Background(), "p1"); !errors.Is(err, ErrNoPodSlots) {
		t.Fatalf("err = %v, want ErrNoPodSlots", err)
	}
	if pauser.resumeCalls != 0 {
		t.Error("the workload was started without a pod slot for it")
	}
	if got, _ := store.FindByProjectID("p1"); got.Status != string(domain.StatusPaused) {
		t.Errorf("status = %s, want PAUSED kept", got.Status)
	}

	svc.SetPodSlots(&fakePodSource{capacity: nodePods(110, 108)}, nil)
	if err := svc.Resume(context.Background(), "p1"); err != nil {
		t.Fatalf("Resume with room: %v", err)
	}
}

// A project stuck in RESUMING already has its database pods; the retry must not be refused for slots they hold.
func TestPauseService_Resume_RetryOfAStuckResumeIsNotCheckedForSlots(t *testing.T) {
	svc, store, pauser, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: string(domain.StatusResuming),
		DeploymentMode: domain.ModeK8s, Tier: domain.Free, Namespace: "o-p1",
	})
	svc.SetPodSlots(&fakePodSource{capacity: nodePods(110, 110)}, nil)

	if err := svc.Resume(context.Background(), "p1"); err != nil {
		t.Fatalf("retry of a stuck resume refused: %v", err)
	}
	if pauser.resumeCalls != 1 {
		t.Errorf("resume calls = %d, want 1", pauser.resumeCalls)
	}
}

// Capacity that cannot be read is not a refusal: the resume goes ahead rather than strand a paused project.
func TestPauseService_Resume_ProceedsWhenPodSlotsCannotBeRead(t *testing.T) {
	svc, store, pauser, _ := setupPauseTest(t)
	store.Create(&domain.DatabaseInstance{
		ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused),
		DeploymentMode: domain.ModeK8s, Tier: domain.Free, Namespace: "o-p1",
	})
	svc.SetPodSlots(&fakePodSource{err: errors.New("api down")}, nil)

	if err := svc.Resume(context.Background(), "p1"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if pauser.resumeCalls != 1 {
		t.Errorf("resumeCalls = %d, want 1", pauser.resumeCalls)
	}
}

type unlistedStore struct{ storage.InstanceStore }

func (unlistedStore) FindAll() ([]*domain.DatabaseInstance, error) { return nil, errors.New("down") }

// The other resumes cannot be listed: the resume still counts its own pods, and goes on when they fit.
func TestAResumeGoesOnWhenTheOtherResumesCannotBeListed(t *testing.T) {
	for free, want := range map[int64]error{10: nil, 1: ErrNoPodSlots} {
		_, store, pauser, _ := setupPauseTest(t)
		store.Create(&domain.DatabaseInstance{
			ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused),
			DeploymentMode: domain.ModeK8s, Tier: domain.Free, Namespace: "o-p1",
		})
		svc := NewPauseService(PauseServiceConfig{Instances: unlistedStore{store},
			Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: pauser}})
		svc.SetPodSlots(&fakePodSource{capacity: k8s.ClusterCapacity{AllocatablePods: free}}, nil)

		if err := svc.Resume(context.Background(), "p1"); !errors.Is(err, want) {
			t.Errorf("%d free: Resume = %v, want %v", free, err, want)
		}
	}
}

// EXC-952: a resume needs slots for the copies the database runs, not the plan's count.
func TestPauseService_Resume_NeedsSlotsForTheCopiesTheDatabaseRuns(t *testing.T) {
	for _, c := range []struct {
		copies int
		free   int
		refuse bool
	}{{1, 2, false}, {3, 3, true}, {3, 4, false}} {
		svc, store, _, _ := setupPauseTest(t)
		store.Create(&domain.DatabaseInstance{
			ProjectID: "p1", OrgID: "o", Status: string(domain.StatusPaused),
			DeploymentMode: domain.ModeK8s, Tier: domain.Standard, Namespace: "o-p1", Copies: &c.copies,
		})
		svc.SetPodSlots(&fakePodSource{capacity: nodePods(110, int64(110-c.free))}, nil)
		err := svc.Resume(context.Background(), "p1")
		if c.refuse != errors.Is(err, ErrNoPodSlots) {
			t.Errorf("%d copies with %d slots free: err = %v, refuse = %v", c.copies, c.free, err, c.refuse)
		}
	}
}
