package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sundayInWindow is inside the default window (Sunday 02:00 UTC, two hours).
var sundayInWindow = time.Date(2026, 11, 29, 2, 30, 0, 0, time.UTC)

type fakeMaintenanceStore struct {
	mu   sync.Mutex
	runs []domain.MaintenanceUpdate
}

func (f *fakeMaintenanceStore) StartMaintenanceUpdate(_ context.Context, run *domain.MaintenanceUpdate) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, existing := range f.runs {
		if existing.ProjectID != run.ProjectID {
			continue
		}
		if existing.Status == domain.MaintenanceRunning {
			return storage.ErrMaintenanceUpdateRunning
		}
		if existing.Window.Equal(run.Window) {
			return storage.ErrMaintenanceWindowServed
		}
	}
	run.Status = domain.MaintenanceRunning
	f.runs = append(f.runs, *run)
	return nil
}

func (f *fakeMaintenanceStore) FinishMaintenanceUpdate(_ context.Context, id, status, errText string, at time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.runs {
		if f.runs[i].ID == id && f.runs[i].Status == domain.MaintenanceRunning {
			f.runs[i].Status, f.runs[i].Error, f.runs[i].FinishedAt = status, errText, &at
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeMaintenanceStore) RunningMaintenanceUpdates(context.Context) ([]domain.MaintenanceUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var running []domain.MaintenanceUpdate
	for _, run := range f.runs {
		if run.Status == domain.MaintenanceRunning {
			running = append(running, run)
		}
	}
	return running, nil
}

func (f *fakeMaintenanceStore) MaintenanceUpdates(_ context.Context, projectID string, limit int) ([]domain.MaintenanceUpdate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var runs []domain.MaintenanceUpdate
	for i := len(f.runs) - 1; i >= 0; i-- {
		if f.runs[i].ProjectID == projectID && len(runs) < limit {
			runs = append(runs, f.runs[i])
		}
	}
	return runs, nil
}

type fakePatcher struct {
	prepareErr error
	rollErr    error
	revertErr  error
	serving    bool
	calls      []string
}

var testPlan = MaintenancePlan{Major: "17", FromImage: "registry.example/pg:17@sha256:aa", ToImage: "registry.example/pg:17@sha256:bb"}

func (p *fakePatcher) Prepare(_ context.Context, inst *domain.DatabaseInstance) (MaintenancePlan, error) {
	p.calls = append(p.calls, "prepare:"+inst.ProjectID)
	return testPlan, p.prepareErr
}

func (p *fakePatcher) Roll(_ context.Context, inst *domain.DatabaseInstance, _ MaintenancePlan) error {
	p.calls = append(p.calls, "roll:"+inst.ProjectID)
	return p.rollErr
}

func (p *fakePatcher) Revert(_ context.Context, inst *domain.DatabaseInstance, _ MaintenancePlan) error {
	p.calls = append(p.calls, "revert:"+inst.ProjectID)
	return p.revertErr
}

func (p *fakePatcher) Serving(context.Context, *domain.DatabaseInstance, MaintenancePlan) (bool, error) {
	return p.serving, nil
}

type fakeInstances struct{ all []*domain.DatabaseInstance }

func (f fakeInstances) FindAll() ([]*domain.DatabaseInstance, error) { return f.all, nil }

type fakeMaintenanceNotifier struct{ sent []domain.MaintenanceUpdate }

func (n *fakeMaintenanceNotifier) NotifyMaintenance(_ context.Context, _ *domain.DatabaseInstance, run domain.MaintenanceUpdate) error {
	n.sent = append(n.sent, run)
	return nil
}

type maintenanceLeader bool

func (l maintenanceLeader) IsLeader(context.Context) (bool, error) { return bool(l), nil }

type maintenanceWorld struct {
	updater  *MaintenanceUpdater
	store    *fakeMaintenanceStore
	patcher  *fakePatcher
	notifier *fakeMaintenanceNotifier
	now      time.Time
	busy     string
	held     []string
}

func eligibleInstance(projectID string) *domain.DatabaseInstance {
	on := true
	return &domain.DatabaseInstance{
		ProjectID: projectID, DBType: domain.PostgreSQL, DeploymentMode: domain.ModeK8s, Namespace: "org-" + projectID,
		PostgresVersion: "17", Status: "ACTIVE", AutoMinorVersionUpgrade: &on,
	}
}

func newMaintenanceWorld(leader bool, instances ...*domain.DatabaseInstance) *maintenanceWorld {
	w := &maintenanceWorld{
		store: &fakeMaintenanceStore{}, patcher: &fakePatcher{}, notifier: &fakeMaintenanceNotifier{}, now: sundayInWindow,
	}
	seq := 0
	w.updater = NewMaintenanceUpdater(MaintenanceUpdaterConfig{
		Instances: fakeInstances{all: instances}, Updates: w.store, Patcher: w.patcher, Notifier: w.notifier,
		Leader: maintenanceLeader(leader),
		Hold: func(_ context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
			w.held = append(w.held, projectID)
			for _, inst := range instances {
				if inst.ProjectID == projectID {
					return inst, func() { /* lease released */ }, nil
				}
			}
			return nil, nil, errors.New("no such project")
		},
		Busy: func(context.Context, string) (string, error) { return w.busy, nil },
		Now:  func() time.Time { return w.now },
		NewID: func() string {
			seq++
			return fmt.Sprintf("run-%d", seq)
		},
	})
	return w
}

func (w *maintenanceWorld) statuses() []string {
	var out []string
	for _, run := range w.store.runs {
		out = append(out, run.ProjectID+":"+run.Status)
	}
	return out
}

func TestMaintenance_UpdatesAnEligibleDatabaseInItsWindow(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.updater.Tick(context.Background())

	if got := w.statuses(); len(got) != 1 || got[0] != "p1:COMPLETED" {
		t.Fatalf("runs = %v", got)
	}
	run := w.store.runs[0]
	if run.FromImage != testPlan.FromImage || run.ToImage != testPlan.ToImage || run.Major != "17" {
		t.Fatalf("run does not record what changed: %+v", run)
	}
	if want := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC); !run.Window.Equal(want) {
		t.Fatalf("window = %v, want %v", run.Window, want)
	}
	if len(w.notifier.sent) != 1 || w.notifier.sent[0].Status != domain.MaintenanceCompleted {
		t.Fatalf("owner not told: %+v", w.notifier.sent)
	}
}

func TestMaintenance_NothingHappensOffTheLeader(t *testing.T) {
	w := newMaintenanceWorld(false, eligibleInstance("p1"))
	w.updater.Tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.store.runs) != 0 {
		t.Fatalf("a follower acted: %v %v", w.patcher.calls, w.store.runs)
	}
}

func TestMaintenance_OutsideTheWindowNothingHappens(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.now = time.Date(2026, 11, 29, 5, 0, 0, 0, time.UTC)
	w.updater.Tick(context.Background())
	if len(w.patcher.calls) != 0 {
		t.Fatalf("patched outside the window: %v", w.patcher.calls)
	}
}

func TestMaintenance_ADatabaseWindowOfItsOwnIsHonoured(t *testing.T) {
	inst := eligibleInstance("p1")
	inst.MaintenanceWindow = "monday 10:00"
	minutes := 60
	inst.MaintenanceWindowDurationMinutes = &minutes
	w := newMaintenanceWorld(true, inst)
	w.updater.Tick(context.Background()) // Sunday 02:30: its own window is Monday
	if len(w.patcher.calls) != 0 {
		t.Fatalf("used the default window instead of its own: %v", w.patcher.calls)
	}
	w.now = time.Date(2026, 11, 30, 10, 15, 0, 0, time.UTC)
	w.updater.Tick(context.Background())
	if got := w.statuses(); len(got) != 1 {
		t.Fatalf("runs = %v", got)
	}
}

func TestMaintenance_OnlyOptedInPostgresOnKubernetes(t *testing.T) {
	off := eligibleInstance("off")
	no := false
	off.AutoMinorVersionUpgrade = &no
	unset := eligibleInstance("unset")
	unset.AutoMinorVersionUpgrade = nil
	mysql := eligibleInstance("mysql")
	mysql.DBType = domain.MySQL
	docker := eligibleInstance("docker")
	docker.DeploymentMode = domain.ModeDocker
	documentdb := eligibleInstance("documentdb")
	documentdb.DocumentDB = true
	paused := eligibleInstance("paused")
	paused.Status = "PAUSED"
	noDB := eligibleInstance("nodb")
	noDB.NoDatabase = true
	w := newMaintenanceWorld(true, off, unset, mysql, docker, documentdb, paused, noDB)
	w.updater.Tick(context.Background())
	if len(w.patcher.calls) != 0 {
		t.Fatalf("touched databases that are not eligible: %v", w.patcher.calls)
	}
}

func TestMaintenance_SkipsWhenBackupUnhealthyOrNothingToDo(t *testing.T) {
	for _, cause := range []error{ErrMaintenanceBackupUnhealthy, ErrMaintenanceNothingToDo} {
		w := newMaintenanceWorld(true, eligibleInstance("p1"))
		w.patcher.prepareErr = fmt.Errorf("%w: detail", cause)
		w.updater.Tick(context.Background())
		if len(w.store.runs) != 0 || len(w.notifier.sent) != 0 {
			t.Fatalf("%v: left a record or mailed: %v", cause, w.store.runs)
		}
		for _, call := range w.patcher.calls {
			if call == "roll:p1" {
				t.Fatalf("%v: rolled anyway", cause)
			}
		}
	}
}

func TestMaintenance_SkipsAProjectWithARunningJob(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.busy = "a major upgrade is running"
	w.updater.Tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.held) != 0 {
		t.Fatalf("acted on a busy project: %v %v", w.patcher.calls, w.held)
	}
}

func TestMaintenance_FailedHealthRollsBackAndTellsTheOwner(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.rollErr = ErrMaintenanceUnhealthy
	w.updater.Tick(context.Background())
	if got := w.statuses(); len(got) != 1 || got[0] != "p1:ROLLED_BACK" {
		t.Fatalf("runs = %v", got)
	}
	if w.patcher.calls[len(w.patcher.calls)-1] != "revert:p1" {
		t.Fatalf("calls = %v, want a revert last", w.patcher.calls)
	}
	if len(w.notifier.sent) != 1 || w.notifier.sent[0].Status != domain.MaintenanceRolledBack || w.notifier.sent[0].Error == "" {
		t.Fatalf("notification = %+v", w.notifier.sent)
	}
}

func TestMaintenance_ARevertThatFailsIsFailedNotRolledBack(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.rollErr = ErrMaintenanceUnhealthy
	w.patcher.revertErr = errors.New("api down")
	w.updater.Tick(context.Background())
	if got := w.statuses(); got[0] != "p1:FAILED" {
		t.Fatalf("runs = %v", got)
	}
	if run := w.store.runs[0]; run.Error == "" || run.Error == "api down" {
		t.Fatalf("error text %q must be fixed wording, not the cause", run.Error)
	}
}

func TestMaintenance_ADatabaseIsServedOncePerWindow(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.rollErr = ErrMaintenanceUnhealthy
	w.updater.Tick(context.Background())
	w.now = w.now.Add(10 * time.Minute)
	w.patcher.calls = nil
	w.updater.Tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.store.runs) != 1 {
		t.Fatalf("retried inside the same window: calls %v runs %v", w.patcher.calls, w.statuses())
	}
	// next week's window runs it again
	w.now = w.now.AddDate(0, 0, 7)
	w.updater.Tick(context.Background())
	if len(w.store.runs) != 2 {
		t.Fatalf("next window did not run: %v", w.statuses())
	}
}

func TestMaintenance_OneUpdateAtATimePerProject(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.store.runs = []domain.MaintenanceUpdate{{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: w.now}}
	w.updater.Tick(context.Background())
	for _, call := range w.patcher.calls {
		if call == "roll:p1" {
			t.Fatal("rolled while an update of the project was still running")
		}
	}
}

func TestMaintenance_ADeadLeadersRunIsSettledByLookingAtTheDatabase(t *testing.T) {
	stale := domain.MaintenanceUpdate{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning, Major: "17",
		FromImage: testPlan.FromImage, ToImage: testPlan.ToImage,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: sundayInWindow.Add(-5 * time.Hour)}

	healthy := newMaintenanceWorld(true, eligibleInstance("p1"))
	healthy.store.runs = []domain.MaintenanceUpdate{stale}
	healthy.patcher.serving = true
	healthy.updater.Tick(context.Background())
	if healthy.store.runs[0].Status != domain.MaintenanceCompleted {
		t.Fatalf("serving on the new image: %v", healthy.statuses())
	}

	sick := newMaintenanceWorld(true, eligibleInstance("p1"))
	sick.store.runs = []domain.MaintenanceUpdate{stale}
	sick.updater.Tick(context.Background())
	if sick.store.runs[0].Status != domain.MaintenanceRolledBack {
		t.Fatalf("not serving: %v", sick.statuses())
	}

	young := stale
	young.StartedAt = sundayInWindow.Add(-time.Minute)
	live := newMaintenanceWorld(true, eligibleInstance("p1"))
	live.store.runs = []domain.MaintenanceUpdate{young}
	live.updater.Tick(context.Background())
	if live.store.runs[0].Status != domain.MaintenanceRunning {
		t.Fatalf("a young run is still its driver's: %v", live.statuses())
	}
}

func TestMaintenance_SequentialAcrossProjects(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("a"), eligibleInstance("b"))
	w.updater.Tick(context.Background())
	if got := w.statuses(); len(got) != 2 || got[0] != "a:COMPLETED" || got[1] != "b:COMPLETED" {
		t.Fatalf("runs = %v", got)
	}
}
