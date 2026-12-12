package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sundayInWindow is inside the default window (Sunday 02:00 UTC, two hours).
var sundayInWindow = time.Date(2026, 11, 29, 2, 30, 0, 0, time.UTC)

type fakeMaintenanceStore struct {
	mu      sync.Mutex
	runs    []domain.MaintenanceUpdate
	skips   map[string]domain.MaintenanceSkip
	choices []string
}

func (f *fakeMaintenanceStore) RecordMaintenanceSkip(_ context.Context, projectID, reason string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.skips == nil {
		f.skips = map[string]domain.MaintenanceSkip{}
	}
	f.skips[projectID] = domain.MaintenanceSkip{Reason: reason, At: at}
	return nil
}

func (f *fakeMaintenanceStore) ClearMaintenanceSkip(_ context.Context, projectID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.skips, projectID)
	return nil
}

func (f *fakeMaintenanceStore) MaintenanceSkip(_ context.Context, projectID string) (*domain.MaintenanceSkip, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if skip, ok := f.skips[projectID]; ok {
		return &skip, nil
	}
	return nil, nil
}

func (f *fakeMaintenanceStore) RecordMaintenanceChoice(_ context.Context, projectID string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.choices = append(f.choices, projectID)
	return nil
}

func (f *fakeMaintenanceStore) BackfillMaintenanceDefault(context.Context) (int64, error) {
	return 0, nil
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
	// stillOnTarget: the cluster still names the update's image and its data
	// is on the update's major, so a revert is safe.
	toImage        string // overrides the plan target: the catalogue moved
	stillOnTarget  bool
	alreadyBack    bool
	cancelOnRevert bool
	cancel         context.CancelFunc
}

var testPlan = MaintenancePlan{Major: "17", FromImage: "registry.example/pg:17@sha256:aa", ToImage: "registry.example/pg:17@sha256:bb"}

func (p *fakePatcher) Prepare(_ context.Context, inst *domain.DatabaseInstance) (MaintenancePlan, error) {
	p.calls = append(p.calls, "prepare:"+inst.ProjectID)
	plan := testPlan
	if p.toImage != "" {
		plan.ToImage = p.toImage
	}
	return plan, p.prepareErr
}

func (p *fakePatcher) Roll(_ context.Context, inst *domain.DatabaseInstance, _ MaintenancePlan) error {
	p.calls = append(p.calls, "roll:"+inst.ProjectID)
	if p.cancel != nil {
		p.cancel() // a deploy stops this replica mid-roll
	}
	return p.rollErr
}

func (p *fakePatcher) AlreadyBack(context.Context, *domain.DatabaseInstance, MaintenancePlan) (bool, error) {
	return p.alreadyBack, nil
}

func (p *fakePatcher) Revert(_ context.Context, inst *domain.DatabaseInstance, _ MaintenancePlan) error {
	p.calls = append(p.calls, "revert:"+inst.ProjectID)
	if p.cancelOnRevert && p.cancel != nil {
		p.cancel()
		return context.Canceled
	}
	return p.revertErr
}

func (p *fakePatcher) Budget() time.Duration { return 45 * time.Minute }

func (p *fakePatcher) RevertSafe(context.Context, *domain.DatabaseInstance, MaintenancePlan) (bool, error) {
	return p.stillOnTarget, nil
}

func (p *fakePatcher) Serving(context.Context, *domain.DatabaseInstance, MaintenancePlan) (bool, error) {
	return p.serving, nil
}

type fakeInstances struct{ all []*domain.DatabaseInstance }

func (f fakeInstances) FindAll() ([]*domain.DatabaseInstance, error) { return f.all, nil }

type fakeMaintenanceNotifier struct {
	mu        sync.Mutex
	sent      []domain.MaintenanceUpdate
	attempts  int
	failFirst int
}

func (n *fakeMaintenanceNotifier) NotifyMaintenance(_ context.Context, _ *domain.DatabaseInstance, run domain.MaintenanceUpdate) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.attempts++
	if n.attempts <= n.failFirst {
		return errors.New("mail provider down")
	}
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
	busyErr  error
	allowed  error
	held     []string
	holdErr  error
	// lease is the project claim Hold gives: one holder at a time, like the
	// real lease, because a settler and the tick's own update may meet.
	lease sync.Mutex
	// heldRow replaces what Hold returns for a project: the row as it is by then.
	heldRow map[string]*domain.DatabaseInstance
	// onHold runs inside Hold: time passes, or the owner changes a setting.
	onHold func()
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
		Leader:  maintenanceLeader(leader),
		Allowed: func(context.Context, string) error { return w.allowed },
		Sleep:   func(context.Context, time.Duration) error { return nil },
		Hold: func(_ context.Context, projectID string) (*domain.DatabaseInstance, func(), error) {
			w.lease.Lock()
			w.held = append(w.held, projectID)
			if w.holdErr != nil {
				w.lease.Unlock()
				return nil, nil, w.holdErr
			}
			if w.onHold != nil {
				w.onHold()
			}
			if row, ok := w.heldRow[projectID]; ok {
				return row, w.lease.Unlock, nil
			}
			for _, inst := range instances {
				if inst.ProjectID == projectID {
					return inst, w.lease.Unlock, nil
				}
			}
			w.lease.Unlock()
			return nil, nil, errors.New("no such project")
		},
		Busy: func(context.Context, string) (string, error) { return w.busy, w.busyErr },
		Now:  func() time.Time { return w.now },
		NewID: func() string {
			seq++
			return fmt.Sprintf("run-%d", seq)
		},
	})
	return w
}

func (w *maintenanceWorld) tick(ctx context.Context) {
	w.updater.Tick(ctx)
	w.updater.Wait()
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
	w.tick(context.Background())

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
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.store.runs) != 0 {
		t.Fatalf("a follower acted: %v %v", w.patcher.calls, w.store.runs)
	}
}

func TestMaintenance_OutsideTheWindowNothingHappens(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.now = time.Date(2026, 11, 29, 5, 0, 0, 0, time.UTC)
	w.tick(context.Background())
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
	w.tick(context.Background()) // Sunday 02:30: its own window is Monday
	if len(w.patcher.calls) != 0 {
		t.Fatalf("used the default window instead of its own: %v", w.patcher.calls)
	}
	w.now = time.Date(2026, 11, 30, 10, 15, 0, 0, time.UTC)
	w.tick(context.Background())
	if got := w.statuses(); len(got) != 1 {
		t.Fatalf("runs = %v", got)
	}
}

func TestMaintenance_OnlyPostgresOnKubernetesThatHasNotOptedOut(t *testing.T) {
	off := eligibleInstance("off")
	no := false
	off.AutoMinorVersionUpgrade = &no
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
	w := newMaintenanceWorld(true, off, mysql, docker, documentdb, paused, noDB)
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 {
		t.Fatalf("touched databases that are not eligible: %v", w.patcher.calls)
	}
}

func TestMaintenance_ADatabaseWithNoSettingTakesPart(t *testing.T) {
	unset := eligibleInstance("unset")
	unset.AutoMinorVersionUpgrade = nil
	w := newMaintenanceWorld(true, unset)
	w.tick(context.Background())
	if !slices.Contains(w.patcher.calls, "roll:unset") {
		t.Fatalf("a database with no setting was left out: %v", w.patcher.calls)
	}
}

func TestMaintenance_ADatabaseThatOptedOutIsSkipped(t *testing.T) {
	off := eligibleInstance("off")
	no := false
	off.AutoMinorVersionUpgrade = &no
	w := newMaintenanceWorld(true, off)
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 {
		t.Fatalf("touched a database that opted out: %v", w.patcher.calls)
	}
}

func TestMaintenance_SkipsWhenBackupUnhealthyOrNothingToDo(t *testing.T) {
	for _, cause := range []error{ErrMaintenanceBackupUnhealthy, ErrMaintenanceNothingToDo} {
		w := newMaintenanceWorld(true, eligibleInstance("p1"))
		w.patcher.prepareErr = fmt.Errorf("%w: detail", cause)
		w.tick(context.Background())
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
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.held) != 0 {
		t.Fatalf("acted on a busy project: %v %v", w.patcher.calls, w.held)
	}
}

func TestMaintenance_FailedHealthRollsBackAndTellsTheOwner(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.rollErr = ErrMaintenanceUnhealthy
	w.tick(context.Background())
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
	w.tick(context.Background())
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
	w.tick(context.Background())
	w.now = w.now.Add(10 * time.Minute)
	w.patcher.calls = nil
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.store.runs) != 1 {
		t.Fatalf("retried inside the same window: calls %v runs %v", w.patcher.calls, w.statuses())
	}
	// next week's window runs it again once the catalogue names another image
	w.now = w.now.AddDate(0, 0, 7)
	w.patcher.toImage = "registry.example/pg:17@sha256:cc"
	w.tick(context.Background())
	if len(w.store.runs) != 2 {
		t.Fatalf("next window did not run: %v", w.statuses())
	}
}

func TestMaintenance_OneUpdateAtATimePerProject(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.store.runs = []domain.MaintenanceUpdate{{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: w.now}}
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 {
		t.Fatalf("looked at the database while an update of it was still running: %v", w.patcher.calls)
	}
}

func TestMaintenance_ADeadLeadersRunIsSettledByLookingAtTheDatabase(t *testing.T) {
	stale := domain.MaintenanceUpdate{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning, Major: "17",
		FromImage: testPlan.FromImage, ToImage: testPlan.ToImage,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: sundayInWindow.Add(-5 * time.Hour)}

	healthy := newMaintenanceWorld(true, eligibleInstance("p1"))
	healthy.store.runs = []domain.MaintenanceUpdate{stale}
	healthy.patcher.serving = true
	healthy.tick(context.Background())
	if healthy.store.runs[0].Status != domain.MaintenanceCompleted {
		t.Fatalf("serving on the new image: %v", healthy.statuses())
	}

	sick := newMaintenanceWorld(true, eligibleInstance("p1"))
	sick.store.runs = []domain.MaintenanceUpdate{stale}
	sick.patcher.stillOnTarget = true
	sick.tick(context.Background())
	if sick.store.runs[0].Status != domain.MaintenanceRolledBack {
		t.Fatalf("not serving: %v", sick.statuses())
	}

	young := stale
	young.StartedAt = sundayInWindow.Add(-time.Minute)
	live := newMaintenanceWorld(true, eligibleInstance("p1"))
	live.store.runs = []domain.MaintenanceUpdate{young}
	live.tick(context.Background())
	if live.store.runs[0].Status != domain.MaintenanceRunning {
		t.Fatalf("a young run is still its driver's: %v", live.statuses())
	}
}

func TestMaintenance_SequentialAcrossProjects(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("a"), eligibleInstance("b"))
	w.tick(context.Background())
	if got := w.statuses(); len(got) != 2 || got[0] != "a:COMPLETED" || got[1] != "b:COMPLETED" {
		t.Fatalf("runs = %v", got)
	}
}

func TestMaintenance_AnErrorReadingBusyLeavesTheProjectAlone(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.busyErr = errors.New("platform database down")
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.held) != 0 {
		t.Fatalf("acted although busy could not be read: %v %v", w.patcher.calls, w.held)
	}
}

func TestMaintenance_ASuspendedOrgIsNotUpdated(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.allowed = errors.New("organisation is suspended")
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.held) != 0 {
		t.Fatalf("updated a project the org guard refuses: %v %v", w.patcher.calls, w.held)
	}
}

func TestMaintenance_ACancelledTickLeavesTheRunForTheSettler(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	ctx, cancel := context.WithCancel(context.Background())
	w.patcher.cancel = cancel
	w.patcher.rollErr = context.Canceled
	w.tick(ctx)
	for _, call := range w.patcher.calls {
		if call == "revert:p1" {
			t.Fatal("reverted on a dead context")
		}
	}
	if got := w.statuses(); len(got) != 1 || got[0] != "p1:RUNNING" {
		t.Fatalf("runs = %v, want the run left RUNNING", got)
	}
	if len(w.notifier.sent) != 0 {
		t.Fatal("told the owner about a run nobody settled")
	}
}

func TestMaintenance_NotStartedWhenTheWindowCannotHoldARollAndItsRollback(t *testing.T) {
	inst := eligibleInstance("p1")
	inst.MaintenanceWindow = "sunday 02:00"
	minutes := 60
	inst.MaintenanceWindowDurationMinutes = &minutes
	w := newMaintenanceWorld(true, inst)                   // budget is 45 minutes
	w.now = time.Date(2026, 11, 29, 2, 30, 0, 0, time.UTC) // 30 minutes left
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 {
		t.Fatalf("started with too little window left: %v", w.patcher.calls)
	}
	w.now = time.Date(2026, 11, 29, 2, 10, 0, 0, time.UTC) // 50 minutes left
	w.tick(context.Background())
	if len(w.store.runs) != 1 {
		t.Fatalf("did not run with enough window left: %v", w.statuses())
	}
}

func TestMaintenance_AStaleRunIsNotRevertedOverSomeoneElsesChange(t *testing.T) {
	stale := domain.MaintenanceUpdate{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning, Major: "17",
		FromImage: testPlan.FromImage, ToImage: testPlan.ToImage,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: sundayInWindow.Add(-5 * time.Hour)}
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.store.runs = []domain.MaintenanceUpdate{stale}
	w.patcher.stillOnTarget = false // the image was changed since
	w.tick(context.Background())
	for _, call := range w.patcher.calls {
		if call == "revert:p1" {
			t.Fatal("reverted a cluster that no longer names the update's image")
		}
	}
	if got := w.store.runs[0].Status; got != domain.MaintenanceFailed {
		t.Fatalf("status = %s, want the record settled as FAILED", got)
	}
}

func TestMaintenance_AStaleRunWaitsWhileTheProjectCannotBeHeld(t *testing.T) {
	stale := domain.MaintenanceUpdate{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning, Major: "17",
		FromImage: testPlan.FromImage, ToImage: testPlan.ToImage,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: sundayInWindow.Add(-5 * time.Hour)}
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.store.runs = []domain.MaintenanceUpdate{stale}
	w.holdErr = errors.New("a restore holds the project")
	w.tick(context.Background())
	if w.store.runs[0].Status != domain.MaintenanceRunning || len(w.patcher.calls) != 0 {
		t.Fatalf("settled without the lock: %v %v", w.statuses(), w.patcher.calls)
	}
}

func TestMaintenance_ARolledBackImageIsNotTriedAgainUntilTheCatalogueChanges(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.rollErr = ErrMaintenanceUnhealthy
	w.tick(context.Background())
	w.now = w.now.AddDate(0, 0, 7)
	w.patcher.calls = nil
	w.tick(context.Background())
	for _, call := range w.patcher.calls {
		if call == "roll:p1" {
			t.Fatal("rolled the image that was rolled back last week")
		}
	}
	if len(w.store.runs) != 1 {
		t.Fatalf("runs = %v", w.statuses())
	}
}

func TestMaintenance_TheOwnerMailIsTriedAgain(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.notifier.failFirst = 2
	w.tick(context.Background())
	if len(w.notifier.sent) != 1 || w.notifier.attempts != 3 {
		t.Fatalf("sent %d after %d attempts", len(w.notifier.sent), w.notifier.attempts)
	}
}

func staleMaintenanceRun() domain.MaintenanceUpdate {
	return domain.MaintenanceUpdate{ID: "old", ProjectID: "p1", Status: domain.MaintenanceRunning, Major: "17",
		FromImage: testPlan.FromImage, ToImage: testPlan.ToImage,
		Window: time.Date(2026, 11, 22, 2, 0, 0, 0, time.UTC), StartedAt: sundayInWindow.Add(-5 * time.Hour)}
}

func TestMaintenance_AShutdownDuringASettleLeavesTheRunOpen(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.store.runs = []domain.MaintenanceUpdate{staleMaintenanceRun()}
	w.patcher.stillOnTarget = true
	ctx, cancel := context.WithCancel(context.Background())
	w.patcher.cancel, w.patcher.cancelOnRevert = cancel, true
	w.tick(ctx)
	if got := w.store.runs[0].Status; got != domain.MaintenanceRunning {
		t.Fatalf("status = %s, want RUNNING for the next settler", got)
	}
	if len(w.notifier.sent) != 0 {
		t.Fatal("mailed the owner about an unsettled run")
	}
}

func TestMaintenance_ASettleThatFindsTheOldImageAlreadyBackClosesQuietly(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.store.runs = []domain.MaintenanceUpdate{staleMaintenanceRun()}
	w.patcher.alreadyBack = true // stopped before the update changed anything, or the revert finished
	w.tick(context.Background())
	if got := w.store.runs[0].Status; got != domain.MaintenanceRolledBack {
		t.Fatalf("status = %s, want ROLLED_BACK", got)
	}
	if len(w.notifier.sent) != 0 {
		t.Fatalf("mailed the owner: %+v", w.notifier.sent)
	}
	for _, call := range w.patcher.calls {
		if call == "revert:p1" {
			t.Fatal("reverted a cluster that is already back")
		}
	}
}

func TestMaintenance_AnOwnerWhoOptsOutMidTickIsNotUpdated(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	out := false
	optedOut := eligibleInstance("p1")
	optedOut.AutoMinorVersionUpgrade = &out
	w.heldRow = map[string]*domain.DatabaseInstance{"p1": optedOut}
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.store.runs) != 0 {
		t.Fatalf("updated a database that opted out before it was held: %v %v", w.patcher.calls, w.store.runs)
	}
}

func TestMaintenance_ADatabaseHeldTooLateInItsWindowIsNotStarted(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.onHold = func() { w.now = time.Date(2026, 11, 29, 3, 30, 0, 0, time.UTC) }
	w.tick(context.Background())
	if len(w.patcher.calls) != 0 || len(w.store.runs) != 0 {
		t.Fatalf("started with less than a roll and its rollback left: %v %v", w.patcher.calls, w.store.runs)
	}
}

func TestMaintenance_TheOwnerCanSeeWhyADatabaseWasSkipped(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.prepareErr = fmt.Errorf("%w: no completed backup yet", ErrMaintenanceBackupUnhealthy)
	w.tick(context.Background())
	skip, _ := w.store.MaintenanceSkip(context.Background(), "p1")
	if skip == nil || skip.Reason != "no completed backup yet" || !skip.At.Equal(sundayInWindow) {
		t.Fatalf("skip = %+v", skip)
	}
	w.patcher.prepareErr = fmt.Errorf("%w: list backups: dial tcp 10.0.0.1:5432: refused", ErrMaintenanceBackupUnhealthy)
	w.tick(context.Background())
	if skip, _ = w.store.MaintenanceSkip(context.Background(), "p1"); skip == nil || skip.Reason != "the backups could not be checked" {
		t.Fatalf("an internal error reached the owner: %+v", skip)
	}
	w.patcher.prepareErr = nil
	w.tick(context.Background())
	if skip, _ = w.store.MaintenanceSkip(context.Background(), "p1"); skip != nil {
		t.Fatalf("the reason stayed after the update started: %+v", skip)
	}
}

func TestMaintenance_ABusyProjectRecordsWhy(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.busy = "a major upgrade is running"
	w.tick(context.Background())
	if skip, _ := w.store.MaintenanceSkip(context.Background(), "p1"); skip == nil || skip.Reason != "a major upgrade is running" {
		t.Fatalf("skip = %+v", skip)
	}
}

func TestMaintenance_NothingToDoClearsAnOldReason(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	_ = w.store.RecordMaintenanceSkip(context.Background(), "p1", "no completed backup yet", sundayInWindow)
	w.patcher.prepareErr = fmt.Errorf("%w: up to date", ErrMaintenanceNothingToDo)
	w.tick(context.Background())
	if skip, _ := w.store.MaintenanceSkip(context.Background(), "p1"); skip != nil {
		t.Fatalf("a database that is up to date still shows a skip: %+v", skip)
	}
}

// A serverless database can be asleep at every window and never take an image
// update. Each window it sleeps through is recorded where its owner reads why,
// so a database left on an old image is never silent (review of PR 1004).
func TestMaintenance_AnAsleepDatabaseRecordsWhyItWasNotUpdated(t *testing.T) {
	w := newMaintenanceWorld(true, eligibleInstance("p1"))
	w.patcher.prepareErr = fmt.Errorf("%w: fenced in the warm pool", ErrMaintenanceAsleep)
	w.tick(context.Background())
	skip, _ := w.store.MaintenanceSkip(context.Background(), "p1")
	if skip == nil || skip.Reason != maintenanceAsleepReason || !skip.At.Equal(sundayInWindow) {
		t.Fatalf("skip = %+v", skip)
	}
	for _, call := range w.patcher.calls {
		if call == "roll:p1" {
			t.Fatal("rolled an asleep database")
		}
	}
}
