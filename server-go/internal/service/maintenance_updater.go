package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Reasons a database is left alone this window. Prepare wraps one with the
// detail; the updater only branches on the kind.
var (
	// ErrMaintenanceNothingToDo: the database already runs the image its
	// major's catalogue entry names.
	ErrMaintenanceNothingToDo = errors.New("the database already runs the current image")
	// ErrMaintenanceBackupUnhealthy: no verified way back, so no update.
	ErrMaintenanceBackupUnhealthy = errors.New("the database's backups are not healthy")
	// ErrMaintenanceUnhealthy: the new image did not serve in time.
	ErrMaintenanceUnhealthy = errors.New("the database did not become healthy on the new image")
)

// Fixed wording for the record and the owner's mail; causes stay in the log.
const (
	maintenanceRolledBackPublic  = "the updated database did not become healthy, so the previous image was put back"
	maintenanceFailedPublic      = "the update did not finish and the database could not be put back on its previous image; the platform team has been alerted"
	maintenanceInterruptedPublic = "the update was interrupted; the database was checked afterwards"
)

// maintenanceStaleAfter is how long an unfinished run belongs to its driver;
// a Roll gives up long before this.
const maintenanceStaleAfter = 3 * time.Hour

// MaintenancePlan is what one update changes: the same major, a newer image.
type MaintenancePlan struct {
	Major     string
	FromImage string
	ToImage   string
}

// MaintenancePatcher is the operator side of an update. The operator does the
// rolling restart itself (replicas first, then a switchover of the primary);
// the patcher only changes the image it is told to run and watches the result.
type MaintenancePatcher interface {
	// Prepare reads the live database and returns the plan, or an error
	// wrapping ErrMaintenanceNothingToDo or ErrMaintenanceBackupUnhealthy.
	Prepare(ctx context.Context, inst *domain.DatabaseInstance) (MaintenancePlan, error)
	// Roll points the database at plan.ToImage and returns once every
	// instance serves on it; ErrMaintenanceUnhealthy when it did not.
	Roll(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) error
	// Revert points the database back at plan.FromImage and returns once it serves.
	Revert(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) error
	// Serving reports whether the database serves on plan.ToImage now.
	Serving(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (bool, error)
}

// MaintenanceNotifier tells the project's owner what an update did.
type MaintenanceNotifier interface {
	NotifyMaintenance(ctx context.Context, inst *domain.DatabaseInstance, run domain.MaintenanceUpdate) error
}

// MaintenanceInstances lists every project.
type MaintenanceInstances interface {
	FindAll() ([]*domain.DatabaseInstance, error)
}

// MaintenanceUpdaterConfig wires an updater; Instances, Updates, Patcher,
// Leader and Hold are required.
type MaintenanceUpdaterConfig struct {
	Instances MaintenanceInstances
	Updates   storage.MaintenanceUpdateStore
	Patcher   MaintenancePatcher
	Notifier  MaintenanceNotifier
	Leader    LeaderChecker
	// Hold claims the project against every other cluster operation and
	// returns it fresh; a project that is not active is refused.
	Hold func(ctx context.Context, projectID string) (*domain.DatabaseInstance, func(), error)
	// Busy names a job running on the project that an update must not meet
	// (empty when none).
	Busy  func(ctx context.Context, projectID string) (string, error)
	Now   func() time.Time
	NewID func() string
}

// MaintenanceUpdater rolls opted-in databases onto the newest vetted image of
// their own major inside their maintenance window (EXC-751).
type MaintenanceUpdater struct {
	MaintenanceUpdaterConfig
}

func NewMaintenanceUpdater(cfg MaintenanceUpdaterConfig) *MaintenanceUpdater {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = randomMaintenanceID
	}
	return &MaintenanceUpdater{cfg}
}

func randomMaintenanceID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return "mu-" + hex.EncodeToString(raw)
}

// StartMaintenanceUpdater ticks every interval until the returned stop runs.
func (u *MaintenanceUpdater) Start(ctx context.Context, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			u.Tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// Tick settles runs a dead leader left open, then updates every eligible
// database whose window is open, one after another.
func (u *MaintenanceUpdater) Tick(ctx context.Context) {
	if !isLeader(ctx, u.Leader) {
		return
	}
	instances, err := u.Instances.FindAll()
	if err != nil {
		log.Printf("maintenance: list projects: %v", err)
		return
	}
	u.settleStale(ctx, instances)
	now := u.Now().UTC()
	for _, inst := range instances {
		if ctx.Err() != nil {
			return
		}
		if window, ok := maintenanceDue(inst, now); ok {
			u.updateOne(ctx, inst.ProjectID, window)
		}
	}
}

// maintenanceEligible: opted in, running Postgres on Kubernetes. MySQL (MOCO),
// DocumentDB and single-host databases are left to their own paths.
func maintenanceEligible(inst *domain.DatabaseInstance) bool {
	onKubernetes := inst.DeploymentMode == "" || inst.DeploymentMode == domain.ModeK8s
	optedIn := inst.AutoMinorVersionUpgrade != nil && *inst.AutoMinorVersionUpgrade
	return optedIn && onKubernetes && inst.DBType == domain.PostgreSQL && !inst.DocumentDB && !inst.NoDatabase &&
		inst.PostgresVersion != "" && inst.Status == "ACTIVE"
}

func maintenanceDue(inst *domain.DatabaseInstance, now time.Time) (time.Time, bool) {
	if !maintenanceEligible(inst) {
		return time.Time{}, false
	}
	minutes := 0
	if inst.MaintenanceWindowDurationMinutes != nil {
		minutes = *inst.MaintenanceWindowDurationMinutes
	}
	slot, err := domain.ParseMaintenanceSlot(inst.MaintenanceWindow, minutes)
	if err != nil {
		log.Printf("maintenance %s: %v", inst.ProjectID, err)
		return time.Time{}, false
	}
	return slot.Occurrence(now)
}

func (u *MaintenanceUpdater) updateOne(ctx context.Context, projectID string, window time.Time) {
	if u.servedInWindow(ctx, projectID, window) {
		return
	}
	if reason, err := u.Busy(ctx, projectID); err != nil || reason != "" {
		log.Printf("maintenance %s: left alone, busy: %q %v", projectID, reason, err)
		return
	}
	inst, release, err := u.Hold(ctx, projectID)
	if err != nil {
		log.Printf("maintenance %s: not claimed: %v", projectID, err)
		return
	}
	defer release()
	plan, err := u.Patcher.Prepare(ctx, inst)
	if err != nil {
		log.Printf("maintenance %s: skipped: %v", projectID, err)
		return
	}
	run := domain.MaintenanceUpdate{
		ID: u.NewID(), ProjectID: projectID, Engine: string(domain.PostgreSQL), Major: plan.Major,
		FromImage: plan.FromImage, ToImage: plan.ToImage, Window: window, StartedAt: u.Now().UTC(),
	}
	if err := u.Updates.StartMaintenanceUpdate(ctx, &run); err != nil {
		log.Printf("maintenance %s: not started: %v", projectID, err)
		return
	}
	status, public := u.roll(ctx, inst, plan)
	u.finish(ctx, inst, run, status, public)
}

func (u *MaintenanceUpdater) servedInWindow(ctx context.Context, projectID string, window time.Time) bool {
	latest, err := u.Updates.MaintenanceUpdates(ctx, projectID, 1)
	if err != nil {
		log.Printf("maintenance %s: read history: %v", projectID, err)
		return true
	}
	return len(latest) == 1 && (latest[0].Window.Equal(window) || !latest[0].Finished())
}

// roll applies the plan and, when the database does not come up healthy, puts
// the old image back.
func (u *MaintenanceUpdater) roll(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (status, public string) {
	err := u.Patcher.Roll(ctx, inst, plan)
	if err == nil {
		return domain.MaintenanceCompleted, ""
	}
	log.Printf("maintenance %s: roll: %v; putting %s back", inst.ProjectID, err, plan.FromImage)
	if revertErr := u.Patcher.Revert(ctx, inst, plan); revertErr != nil {
		log.Printf("maintenance %s: revert: %v", inst.ProjectID, revertErr)
		return domain.MaintenanceFailed, maintenanceFailedPublic
	}
	return domain.MaintenanceRolledBack, maintenanceRolledBackPublic
}

func (u *MaintenanceUpdater) finish(ctx context.Context, inst *domain.DatabaseInstance, run domain.MaintenanceUpdate, status, public string) {
	at := u.Now().UTC()
	// The record outlives a cancelled tick: a run left RUNNING is settled
	// only after maintenanceStaleAfter.
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	done, err := u.Updates.FinishMaintenanceUpdate(writeCtx, run.ID, status, public, at)
	if err != nil || !done {
		log.Printf("maintenance %s: record %s: %v (applied %v)", run.ProjectID, status, err, done)
		return
	}
	run.Status, run.Error, run.FinishedAt = status, public, &at
	if u.Notifier == nil {
		return
	}
	if err := u.Notifier.NotifyMaintenance(writeCtx, inst, run); err != nil {
		log.Printf("maintenance %s: notify owner: %v", run.ProjectID, err)
	}
}

// settleStale ends runs whose driver is gone by looking at the database: on
// the new image and serving is COMPLETED, anything else is put back.
func (u *MaintenanceUpdater) settleStale(ctx context.Context, instances []*domain.DatabaseInstance) {
	running, err := u.Updates.RunningMaintenanceUpdates(ctx)
	if err != nil {
		log.Printf("maintenance: read running updates: %v", err)
		return
	}
	byProject := make(map[string]*domain.DatabaseInstance, len(instances))
	for _, inst := range instances {
		byProject[inst.ProjectID] = inst
	}
	for _, run := range running {
		inst := byProject[run.ProjectID]
		if inst == nil || u.Now().Sub(run.StartedAt) < maintenanceStaleAfter {
			continue
		}
		plan := MaintenancePlan{Major: run.Major, FromImage: run.FromImage, ToImage: run.ToImage}
		status, public := domain.MaintenanceCompleted, ""
		if serving, err := u.Patcher.Serving(ctx, inst, plan); err != nil || !serving {
			status, public = u.settleByRevert(ctx, inst, plan)
		}
		u.finish(ctx, inst, run, status, firstNonEmpty(public, maintenanceInterruptedPublic))
	}
}

func (u *MaintenanceUpdater) settleByRevert(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (string, string) {
	if err := u.Patcher.Revert(ctx, inst, plan); err != nil {
		log.Printf("maintenance %s: settle revert: %v", inst.ProjectID, err)
		return domain.MaintenanceFailed, maintenanceFailedPublic
	}
	return domain.MaintenanceRolledBack, maintenanceRolledBackPublic
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
