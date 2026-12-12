package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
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
	// ErrMaintenanceAsleep: the database is asleep in the serverless warm pool
	// (EXC-994); it is left alone this window, and its owner is told why.
	ErrMaintenanceAsleep = errors.New("the database is asleep")
	// ErrMaintenanceUnhealthy: the new image did not serve in time.
	ErrMaintenanceUnhealthy = errors.New("the database did not become healthy on the new image")
)

// Fixed wording for the record and the owner's mail; causes stay in the log.
const (
	maintenanceRolledBackPublic  = "the updated database did not become healthy, so the previous image was put back"
	maintenanceFailedPublic      = "the update did not finish and the database could not be put back on its previous image; please check the database in the dashboard and contact support if it is not serving"
	maintenanceInterruptedPublic = "the update was interrupted; the database was checked afterwards"
	maintenanceChangedPublic     = "the update was interrupted and the database was changed since, so nothing was put back"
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
	// wrapping ErrMaintenanceNothingToDo, ErrMaintenanceAsleep or ErrMaintenanceBackupUnhealthy.
	Prepare(ctx context.Context, inst *domain.DatabaseInstance) (MaintenancePlan, error)
	// Roll points the database at plan.ToImage and returns once every
	// instance serves on it; ErrMaintenanceUnhealthy when it did not.
	Roll(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) error
	// Revert points the database back at plan.FromImage and returns once it serves.
	Revert(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) error
	// Budget is the longest a roll and its rollback can take together.
	Budget() time.Duration
	// RevertSafe reports whether the cluster still names plan.ToImage and its
	// data is still on plan.Major: only then is putting plan.FromImage back
	// undoing this update and nobody else's change.
	RevertSafe(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (bool, error)
	// AlreadyBack reports whether the cluster already names plan.FromImage on
	// plan.Major, so there is nothing left to revert.
	AlreadyBack(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (bool, error)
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
	Busy func(ctx context.Context, projectID string) (string, error)
	// Allowed refuses a project whose organisation is suspended or otherwise
	// blocked (the abuse guard).
	Allowed func(ctx context.Context, projectID string) error
	Now     func() time.Time
	NewID   func() string
	// Sleep spaces the owner mail's retries.
	Sleep func(context.Context, time.Duration) error
}

// MaintenanceUpdater rolls opted-in databases onto the newest vetted image of
// their own major inside their maintenance window (EXC-751).
type MaintenanceUpdater struct {
	MaintenanceUpdaterConfig
	mu       sync.Mutex
	settling map[string]bool
	async    sync.WaitGroup
}

func NewMaintenanceUpdater(cfg MaintenanceUpdaterConfig) *MaintenanceUpdater {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = randomMaintenanceID
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepCtx
	}
	if cfg.Allowed == nil {
		cfg.Allowed = func(context.Context, string) error { return nil }
	}
	return &MaintenanceUpdater{MaintenanceUpdaterConfig: cfg, settling: map[string]bool{}}
}

// Wait returns once every settle started by a tick has ended.
func (u *MaintenanceUpdater) Wait() { u.async.Wait() }

func randomMaintenanceID() string {
	raw := make([]byte, 12)
	_, _ = rand.Read(raw)
	return "mu-" + hex.EncodeToString(raw)
}

// Start ticks every interval until the returned stop runs.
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
		u.Wait()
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
	u.settleStale(ctx)
	now := u.Now().UTC()
	for _, inst := range instances {
		if ctx.Err() != nil {
			return
		}
		if window, ok := maintenanceDue(inst, now, u.Patcher.Budget()); ok {
			u.updateOne(ctx, inst.ProjectID, window)
		}
	}
}

// maintenanceDue returns the open window's start when the project is eligible
// and enough of the window is left for a roll and its rollback.
func maintenanceDue(inst *domain.DatabaseInstance, now time.Time, budget time.Duration) (time.Time, bool) {
	if !domain.UpdatesRun(inst) {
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
	return slot.RunnableOccurrence(now, budget)
}

func (u *MaintenanceUpdater) updateOne(ctx context.Context, projectID string, window time.Time) {
	if u.servedInWindow(ctx, projectID, window) {
		return
	}
	if err := u.Allowed(ctx, projectID); err != nil {
		log.Printf("maintenance %s: not allowed: %v", projectID, err)
		return
	}
	if reason, err := u.Busy(ctx, projectID); err != nil || reason != "" {
		log.Printf("maintenance %s: left alone, busy: %q %v", projectID, reason, err)
		if err == nil {
			u.recordSkip(ctx, projectID, reason)
		}
		return
	}
	inst, release, err := u.Hold(ctx, projectID)
	if err != nil {
		log.Printf("maintenance %s: not claimed: %v", projectID, err)
		return
	}
	defer release()
	// The list the tick walks is minutes old and earlier updates took their time:
	// the owner may have opted out, or the window may be nearly over.
	window, due := maintenanceDue(inst, u.Now().UTC(), u.Patcher.Budget())
	if !due {
		log.Printf("maintenance %s: no longer due once held; left alone", projectID)
		return
	}
	plan, err := u.Patcher.Prepare(ctx, inst)
	if err != nil {
		log.Printf("maintenance %s: skipped: %v", projectID, err)
		u.settleSkip(ctx, projectID, err)
		return
	}
	if u.alreadyFailedOn(ctx, projectID, plan.ToImage) {
		log.Printf("maintenance %s: %s failed here before; waiting for a newer catalogue image", projectID, plan.ToImage)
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
	u.clearSkip(ctx, projectID)
	status, public := u.roll(ctx, inst, plan)
	if status == "" {
		log.Printf("maintenance %s: stopped mid-update; the run stays open for the settler", projectID)
		return
	}
	u.finish(ctx, inst, run, status, public)
}

// alreadyFailedOn: the project's latest run went to image and did not complete,
// so it is not tried again until the catalogue names another image.
func (u *MaintenanceUpdater) alreadyFailedOn(ctx context.Context, projectID, image string) bool {
	latest, err := u.Updates.MaintenanceUpdates(ctx, projectID, 1)
	if err != nil || len(latest) == 0 {
		return err != nil
	}
	return latest[0].ToImage == image && latest[0].Status != domain.MaintenanceCompleted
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
	if ctx.Err() != nil {
		// This replica is stopping: nothing can be reverted from a dead
		// context, and the roll may still finish. The settler decides later.
		return "", ""
	}
	log.Printf("maintenance %s: roll: %v; putting %s back", inst.ProjectID, err, plan.FromImage)
	if revertErr := u.Patcher.Revert(ctx, inst, plan); revertErr != nil {
		log.Printf("maintenance %s: revert: %v", inst.ProjectID, revertErr)
		return domain.MaintenanceFailed, maintenanceFailedPublic
	}
	return domain.MaintenanceRolledBack, maintenanceRolledBackPublic
}

func (u *MaintenanceUpdater) finish(ctx context.Context, inst *domain.DatabaseInstance, run domain.MaintenanceUpdate, status, public string) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	finished, ok := u.recordFinish(writeCtx, run, status, public)
	if !ok || u.Notifier == nil {
		return
	}
	u.notify(writeCtx, inst, finished)
}

// record ends the run in the store without telling the owner.
func (u *MaintenanceUpdater) record(ctx context.Context, run domain.MaintenanceUpdate, status, public string) {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	u.recordFinish(writeCtx, run, status, public)
}

// recordFinish writes the end of a run; the record outlives a cancelled tick.
func (u *MaintenanceUpdater) recordFinish(ctx context.Context, run domain.MaintenanceUpdate, status, public string) (domain.MaintenanceUpdate, bool) {
	at := u.Now().UTC()
	done, err := u.Updates.FinishMaintenanceUpdate(ctx, run.ID, status, public, at)
	if err != nil || !done {
		log.Printf("maintenance %s: record %s: %v (applied %v)", run.ProjectID, status, err, done)
		return run, false
	}
	run.Status, run.Error, run.FinishedAt = status, public, &at
	return run, true
}

// maintenanceMailAttempts is how often the owner mail is tried; a mail that
// cannot be sent never changes the run.
const maintenanceMailAttempts = 3

func (u *MaintenanceUpdater) notify(ctx context.Context, inst *domain.DatabaseInstance, run domain.MaintenanceUpdate) {
	var err error
	for attempt := 1; attempt <= maintenanceMailAttempts; attempt++ {
		if err = u.Notifier.NotifyMaintenance(ctx, inst, run); err == nil {
			return
		}
		if errors.Is(err, email.ErrNotConfigured) || errors.Is(err, errNoOwnerEmail) {
			break
		}
		if u.Sleep(ctx, time.Duration(attempt)*5*time.Second) != nil {
			break
		}
	}
	log.Printf("maintenance %s: notify owner: %v", run.ProjectID, err)
}

// settleStale ends runs whose driver is gone, one goroutine per project so a
// slow rollback never holds the tick. Each takes the project lock first, and a
// project that cannot be held keeps its run open for the next tick.
func (u *MaintenanceUpdater) settleStale(ctx context.Context) {
	running, err := u.Updates.RunningMaintenanceUpdates(ctx)
	if err != nil {
		log.Printf("maintenance: read running updates: %v", err)
		return
	}
	for _, run := range running {
		if u.Now().Sub(run.StartedAt) < maintenanceStaleAfter || !u.beginSettling(run.ProjectID) {
			continue
		}
		u.async.Add(1)
		go func() {
			defer u.async.Done()
			defer u.endSettling(run.ProjectID)
			u.settleOne(ctx, run)
		}()
	}
}

func (u *MaintenanceUpdater) beginSettling(projectID string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.settling[projectID] {
		return false
	}
	u.settling[projectID] = true
	return true
}

func (u *MaintenanceUpdater) endSettling(projectID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.settling, projectID)
}

// settleOne: serving on the new image is COMPLETED; otherwise the old image is
// put back only while the cluster still names the update's image and major.
func (u *MaintenanceUpdater) settleOne(ctx context.Context, run domain.MaintenanceUpdate) {
	inst, release, err := u.Hold(ctx, run.ProjectID)
	if err != nil {
		log.Printf("maintenance %s: stale run waits, project not held: %v", run.ProjectID, err)
		return
	}
	defer release()
	plan := MaintenancePlan{Major: run.Major, FromImage: run.FromImage, ToImage: run.ToImage}
	if serving, err := u.Patcher.Serving(ctx, inst, plan); err == nil && serving {
		u.finish(ctx, inst, run, domain.MaintenanceCompleted, maintenanceInterruptedPublic)
		return
	}
	if ctx.Err() != nil {
		return
	}
	if back, err := u.Patcher.AlreadyBack(ctx, inst, plan); err == nil && back {
		// The revert was stopped before it changed anything, or finished: the
		// database is where it started, so the record closes without a mail.
		u.record(ctx, run, domain.MaintenanceRolledBack, maintenanceRolledBackPublic)
		return
	}
	safe, err := u.Patcher.RevertSafe(ctx, inst, plan)
	if err != nil {
		log.Printf("maintenance %s: stale run waits, cluster unreadable: %v", run.ProjectID, err)
		return
	}
	status, public := domain.MaintenanceFailed, maintenanceChangedPublic
	if safe {
		status, public = u.settleByRevert(ctx, inst, plan)
		if status == "" {
			return
		}
	}
	u.finish(ctx, inst, run, status, public)
}

func (u *MaintenanceUpdater) settleByRevert(ctx context.Context, inst *domain.DatabaseInstance, plan MaintenancePlan) (string, string) {
	if err := u.Patcher.Revert(ctx, inst, plan); err != nil {
		if ctx.Err() != nil {
			return "", ""
		}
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

// settleSkip tells the owner why a database was left alone, or clears an old
// reason when there is nothing left to update.
func (u *MaintenanceUpdater) settleSkip(ctx context.Context, projectID string, cause error) {
	switch {
	case errors.Is(cause, ErrMaintenanceNothingToDo):
		u.clearSkip(ctx, projectID)
	case errors.Is(cause, ErrMaintenanceBackupUnhealthy):
		u.recordSkip(ctx, projectID, ownerSkipReason(cause))
	case errors.Is(cause, ErrMaintenanceAsleep):
		// A database asleep at every window would otherwise keep an old image,
		// security fixes included, with no signal to anyone (review of PR 1004).
		u.recordSkip(ctx, projectID, maintenanceAsleepReason)
	}
}

// maintenanceAsleepReason is what the owner reads when a window found the database asleep.
const maintenanceAsleepReason = "the database was asleep during its maintenance window, so it still runs its previous image; it is updated in a window when it is awake"

// ownerSkipReason is what an owner may read of a backup refusal: the plain
// cause, never an error from a driver or the cluster.
func ownerSkipReason(cause error) string {
	reason := strings.TrimPrefix(cause.Error(), ErrMaintenanceBackupUnhealthy.Error()+": ")
	if strings.HasPrefix(reason, "list backups:") {
		return "the backups could not be checked"
	}
	return reason
}

func (u *MaintenanceUpdater) recordSkip(ctx context.Context, projectID, reason string) {
	if err := u.Updates.RecordMaintenanceSkip(ctx, projectID, reason, u.Now().UTC()); err != nil {
		log.Printf("maintenance %s: record skip: %v", projectID, err)
	}
}

func (u *MaintenanceUpdater) clearSkip(ctx context.Context, projectID string) {
	if err := u.Updates.ClearMaintenanceSkip(ctx, projectID); err != nil {
		log.Printf("maintenance %s: clear skip: %v", projectID, err)
	}
}
