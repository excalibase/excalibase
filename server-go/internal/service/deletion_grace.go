package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	// DeletionGracePeriod is how long a deleted project is kept stopped, with
	// its disk, before the sweep hard-deletes it (owner decision 2026-09-28).
	DeletionGracePeriod = 7 * 24 * time.Hour
	// RetainedBackupPeriod is how long a deleted project's kept backups stay
	// in the object store after the hard delete. 13 days, so that the 7-day wait
	// and the kept backups end by day 20 (owner decision 2026-12-22, the
	// 20-day rule; first set to 14 days on 2026-09-28).
	RetainedBackupPeriod = 13 * 24 * time.Hour
	// PauseReasonDeletion is the pause reason a scheduled deletion records.
	PauseReasonDeletion = "deletion"
)

var (
	// ErrDeletionGraceUnavailable means the project cannot be stopped for its
	// grace period because no pause service is wired. Nothing is deleted.
	ErrDeletionGraceUnavailable = errors.New("project deletion needs the pause service, which is not configured")
	// ErrNotScheduledForDeletion is returned when a cancel names a project
	// that is not in its deletion grace period.
	ErrNotScheduledForDeletion = errors.New("project is not scheduled for deletion")
	// ErrScheduledForDeletion is returned when a change is asked of a project
	// in its deletion grace period.
	ErrScheduledForDeletion = errors.New("project is scheduled for deletion; cancel the deletion first")
	// ErrDeletionStopFailed means the project could not be stopped for its
	// grace period, so it was not scheduled and nothing was deleted.
	ErrDeletionStopFailed = errors.New("project could not be stopped for deletion")
	// ErrDeletionNotDue is what the sweep gets for a project that was listed
	// as due but, re-read under the lease, no longer is.
	ErrDeletionNotDue = errors.New("project deletion is not due")
)

// DeletionPauser stops a project's workload, with a backup first unless its
// major upgrade is left open. PauseService implements it. stopApps runs once
// the pause is recorded, so a pause the store refuses stops nothing.
type DeletionPauser interface {
	PauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error) error
	StopOpenUpgrade(ctx context.Context, inst *domain.DatabaseInstance) error
}

// SetDeletionPauser wires the pause a scheduled deletion stops the project with.
func (s *ProvisioningService) SetDeletionPauser(p DeletionPauser) {
	s.deletionPauser = p
	if reporter, ok := p.(deletionDropReporter); ok {
		reporter.OnDeletionDropped(s.restoreServing)
	}
}

// ProjectWorkloadStopper stops what a project serves besides its database:
// its apps, their routes and custom domains, and its function runtime.
// AppDeployService implements it.
type ProjectWorkloadStopper interface {
	StopProjectWorkloads(ctx context.Context, projectID string) error
	RestartFunctionRuntime(ctx context.Context, projectID string) error
}

// ProjectWorkloadTeardown removes what a project's apps left where no
// namespace deletion takes it: a single host's containers, disks and network.
type ProjectWorkloadTeardown interface {
	TeardownProject(ctx context.Context, projectID, namespace string) error
}

// SetProjectWorkloadTeardown wires the removal of a deleted project's app workloads.
func (s *ProvisioningService) SetProjectWorkloadTeardown(t ProjectWorkloadTeardown) {
	s.workloadTeardown = t
}

func (s *ProvisioningService) teardownAppWorkloads(ctx context.Context, inst *domain.DatabaseInstance) error {
	return s.workloadTeardown.TeardownProject(ctx, inst.ProjectID, inst.Namespace)
}

// SetProjectWorkloadStopper wires the stop a deletion runs before anything else.
func (s *ProvisioningService) SetProjectWorkloadStopper(w ProjectWorkloadStopper) { s.workloads = w }

// ProjectSiteRouter takes a project's sites off their hostnames for its
// deletion grace period and serves them again on a cancel (EXC-353).
type ProjectSiteRouter interface {
	UnrouteProjectSites(ctx context.Context, projectID string) error
	RouteProjectSites(ctx context.Context, projectID string) error
}

// SetSiteRouter wires the sites a scheduled deletion takes offline.
func (s *ProvisioningService) SetSiteRouter(r ProjectSiteRouter) { s.siteRouter = r }

// stopWorkloads takes a project being deleted off the internet. The grace
// period keeps data only: nothing of the project may answer while it runs.
func (s *ProvisioningService) stopWorkloads(ctx context.Context, projectID string) error {
	if s.workloads != nil {
		if err := s.workloads.StopProjectWorkloads(ctx, projectID); err != nil {
			return fmt.Errorf("%w: stop the project's apps: %w", ErrDeletionStopFailed, err)
		}
	}
	if s.siteRouter != nil {
		if err := s.siteRouter.UnrouteProjectSites(ctx, projectID); err != nil {
			return fmt.Errorf("%w: take the project's sites offline: %w", ErrDeletionStopFailed, err)
		}
	}
	return nil
}

// SetRetainedBackupStore wires the record of deleted projects' kept backups.
func (s *ProvisioningService) SetRetainedBackupStore(r storage.RetainedBackupStore) {
	s.retainedBackups = r
}

// SetDeletionClock replaces time.Now for the grace and retention dates.
func (s *ProvisioningService) SetDeletionClock(now func() time.Time) { s.deletionNow = now }

func (s *ProvisioningService) deletionClock() time.Time {
	if s.deletionNow != nil {
		return s.deletionNow()
	}
	return time.Now()
}

// holdsCustomerData reports whether a project in this status has a database
// worth a grace period. Anything else (FAILED, RESTORING, a teardown already
// running) is deleted at once, as before. A RESUMING project is not paused by
// the pause service, so its schedule is refused until it settles. UPGRADING is
// answered before this: it holds data, and no pause takes it.
func holdsCustomerData(status string) bool {
	switch status {
	case string(domain.StatusActive), string(domain.StatusPaused), string(domain.StatusPausing),
		string(domain.StatusResuming):
		return true
	}
	return false
}

func isProtected(inst *domain.DatabaseInstance) bool {
	return inst.DeletionProtection != nil && *inst.DeletionProtection
}

// ScheduleDeletion is what DELETE does. A project holding data is stopped
// (backup first, disk kept) and marked PENDING_DELETION until the grace
// period ends; any other project is deleted at once. It returns the scheduled
// row, or nil when the project was deleted.
func (s *ProvisioningService) ScheduleDeletion(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	answered, scheduled, err := s.admitDeletion(ctx, projectID, opts, s.deprovisionNow)
	if answered || err != nil {
		return scheduled, err
	}
	// The pause waits for a backup; a caller hanging up must not leave the
	// project half paused. The pause bounds itself (EXCALIBASE_PAUSE_TIMEOUT).
	ctx = context.WithoutCancel(ctx)
	if err := s.recordDeletionRequest(projectID, opts); err != nil {
		return nil, err
	}
	if err := s.deletionPauser.PauseForDeletion(ctx, projectID, s.appsStopperFor(projectID)); err != nil {
		return nil, s.orGoesOn(projectID, deletionStopError(err))
	}
	scheduled, err = s.markPendingDeletion(ctx, projectID, opts)
	if err != nil {
		return nil, s.orGoesOn(projectID, err)
	}
	return scheduled, nil
}

// appsStopperFor is the stop a deletion's pause runs once it is recorded: the apps stop answering now, not once
// the database's backup is done.
func (s *ProvisioningService) appsStopperFor(projectID string) func(context.Context) error {
	return func(ctx context.Context) error { return s.stopForDeletion(ctx, projectID) }
}

// BackgroundPauser starts a deletion's pause and answers once it is recorded and the apps stopped (PauseService).
type BackgroundPauser interface {
	StartPauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error, done func(error)) (bool, error)
}

// ScheduleDeletionInBackground answers DELETE without waiting for the stop
// (EXC-473): once the pause is recorded it returns the project PAUSING, and
// the project is marked PENDING_DELETION when the stop completes. A stop that
// does not complete leaves the pause's failure on the project and schedules
// nothing. A project with nothing to stop is answered as ScheduleDeletion does.
func (s *ProvisioningService) ScheduleDeletionInBackground(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	pauser, ok := s.deletionPauser.(BackgroundPauser)
	if !ok {
		return s.ScheduleDeletion(ctx, projectID, opts)
	}
	answered, scheduled, err := s.admitDeletion(ctx, projectID, opts, s.deprovisionDetached)
	if answered || err != nil {
		return scheduled, err
	}
	ctx = context.WithoutCancel(ctx)
	if err := s.recordDeletionRequest(projectID, opts); err != nil {
		return nil, err
	}
	started, err := pauser.StartPauseForDeletion(ctx, projectID, s.appsStopperFor(projectID), func(err error) {
		s.finishDeletionStop(ctx, projectID, opts, err)
	})
	if err != nil {
		return nil, s.orGoesOn(projectID, deletionStopError(err))
	}
	if !started {
		// Already stopped: nothing to wait for.
		scheduled, err = s.markPendingDeletion(ctx, projectID, opts)
		if err != nil {
			return nil, s.orGoesOn(projectID, err)
		}
		return scheduled, nil
	}
	return s.store.FindByProjectID(projectID)
}

// finishDeletionStop schedules the deletion once its stop completed. The
// stop's own failure is already on the project.
func (s *ProvisioningService) finishDeletionStop(ctx context.Context, projectID string, opts DeprovisionOptions, stopErr error) {
	if stopErr != nil {
		log.Printf("action=schedule_deletion project=%s status=not_stopped err=%v", projectID, stopErr)
		return
	}
	if _, err := s.markPendingDeletion(ctx, projectID, opts); err != nil {
		log.Printf("action=schedule_deletion project=%s status=not_scheduled err=%v", projectID, err)
	}
}

// deprovisionNow deletes the project in the answer; it returns no row.
func (s *ProvisioningService) deprovisionNow(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	return nil, s.DeprovisionWithOptions(ctx, projectID, opts)
}

// deprovisionDetached answers with the row DELETING and tears it down in the background.
func (s *ProvisioningService) deprovisionDetached(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	if err := s.DeprovisionInBackground(ctx, projectID, opts); err != nil {
		return nil, err
	}
	return s.store.FindByProjectID(projectID)
}

// errForProjectFmt names the project an error is about.
const errForProjectFmt = "%w for %s"

// refuseGrace refuses a grace period the project or this install cannot give.
func (s *ProvisioningService) refuseGrace(inst *domain.DatabaseInstance, opts DeprovisionOptions) error {
	if isProtected(inst) {
		return fmt.Errorf(errForProjectFmt, ErrDeletionProtected, inst.ProjectID)
	}
	if opts.DeleteBackups != nil && *opts.DeleteBackups && s.backupPurger == nil {
		return ErrBackupPurgeNotConfigured
	}
	if !inst.NoDatabase && s.deletionPauser == nil {
		return ErrDeletionGraceUnavailable
	}
	return nil
}

// admitDeletion answers what needs no stop: a repeated DELETE, a project
// deleted at once by deprovision, one without a database, or a refusal.
// answered is false when the project must be stopped before it is scheduled.
func (s *ProvisioningService) admitDeletion(ctx context.Context, projectID string, opts DeprovisionOptions,
	deprovision func(context.Context, string, DeprovisionOptions) (*domain.DatabaseInstance, error)) (bool, *domain.DatabaseInstance, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return true, nil, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	if err := s.refuseWhileOthersDependOn(ctx, inst); err != nil {
		return true, nil, err
	}
	if err := s.checkExpectedLast(ctx, inst, opts); err != nil {
		return true, nil, err
	}
	if inst.Status == string(domain.StatusPendingDeletion) {
		scheduled, err := s.updatePendingChoice(ctx, inst, opts)
		return true, scheduled, err
	}
	upgrading := inst.Status == string(domain.StatusUpgrading)
	if !upgrading && !holdsCustomerData(inst.Status) {
		deleting, err := deprovision(ctx, projectID, opts)
		return true, deleting, err
	}
	if err := s.refuseGrace(inst, opts); err != nil {
		return true, nil, err
	}
	if inst.NoDatabase {
		// No database to stop: the grace period keeps the project's files,
		// stopped apps and settings. An add fills a project without a database, so none stands beside it.
		if err := s.stopForDeletion(context.WithoutCancel(ctx), projectID); err != nil {
			s.restoreServing(ctx, projectID)
			return true, nil, err
		}
		scheduled, err := s.markPendingDeletion(ctx, projectID, opts)
		return true, scheduled, err
	}
	if upgrading {
		scheduled, err := s.scheduleOpenUpgrade(ctx, projectID, opts)
		return true, scheduled, err
	}
	return false, nil, nil
}

// scheduleOpenUpgrade gives a project whose upgrade nobody is driving its grace
// period; a driver at work holds the lease, and the caller is told to retry.
// Recovery leaves it alone while it is scheduled. The run stays open under the
// step kept on the row, which a cancel returns to.
func (s *ProvisioningService) scheduleOpenUpgrade(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	ctx = context.WithoutCancel(ctx)
	release, err := s.holdLifecycle(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer release()
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	if inst.Status != string(domain.StatusUpgrading) {
		return nil, fmt.Errorf("%w: %s is %s", storage.ErrProjectStatusChanged, projectID, inst.Status)
	}
	if isProtected(inst) {
		return nil, fmt.Errorf("%w for %s", ErrDeletionProtected, projectID)
	}
	if err := s.stopOpenUpgradeForDeletion(ctx, inst); err != nil {
		return nil, err
	}
	return s.writePendingDeletion(ctx, inst, opts, string(domain.StatusUpgrading), domain.MajorUpgradeStepWaiting)
}

// stopOpenUpgradeForDeletion records the deletion on the upgrading row first, in the write the store refuses
// while a database beside the project's own stays, then stops the apps and the database. A stop that fails
// takes the record back.
func (s *ProvisioningService) stopOpenUpgradeForDeletion(ctx context.Context, inst *domain.DatabaseInstance) error {
	before := inst.PauseReason
	inst.PauseReason = PauseReasonDeletion
	if err := s.store.UpdateIfStatus(inst, string(domain.StatusUpgrading)); err != nil {
		inst.PauseReason = before
		return deletionStopError(err)
	}
	stopErr := s.stopForDeletion(ctx, inst.ProjectID)
	if stopErr == nil {
		stopErr = s.deletionPauser.StopOpenUpgrade(ctx, inst)
	}
	if stopErr == nil {
		return nil
	}
	inst.PauseReason = before
	if err := s.store.UpdateIfStatus(inst, string(domain.StatusUpgrading)); err != nil {
		log.Printf("ERROR: take the deletion of %s back after its upgrade did not stop: %v", inst.ProjectID, err)
	}
	s.restoreServing(ctx, inst.ProjectID)
	return deletionStopError(stopErr)
}

func deletionStopError(err error) error {
	if errors.Is(err, ErrDeletionStopFailed) {
		return err
	}
	// A sibling added meanwhile refused the stop before anything stopped: the caller is told which, as is.
	var held *storage.AppsNamespaceHeldError
	if errors.As(err, &held) {
		return held
	}
	if errors.Is(err, ErrPauseUnsupported) {
		return fmt.Errorf("%w: %w", ErrDeletionGraceUnavailable, err)
	}
	return fmt.Errorf("%w: %w", ErrDeletionStopFailed, err)
}

// settledStatus is the status a project holds while its deletion is pending
// or once it is cancelled: PAUSED for a project whose database was stopped,
// ACTIVE for one that had no database to stop.
func settledStatus(inst *domain.DatabaseInstance) string {
	if inst.NoDatabase {
		return string(domain.StatusActive)
	}
	return string(domain.StatusPaused)
}

// cancelledStatus is what a cancel returns to: a major upgrade left open goes
// back to being checked, since nothing says its database is good to resume.
func cancelledStatus(inst *domain.DatabaseInstance) string {
	if inst.CurrentStep == domain.MajorUpgradeStepWaiting {
		return string(domain.StatusUpgrading)
	}
	return settledStatus(inst)
}

// holdLifecycle takes the per-project lease deletion, pause and resume share.
func (s *ProvisioningService) holdLifecycle(ctx context.Context, projectID string) (func(), error) {
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationDeletion)
	if err != nil {
		return nil, fmt.Errorf("claim project %s: %w", projectID, err)
	}
	if !claimed {
		return nil, fmt.Errorf("%w (%s)", ErrProjectOperationRunning, projectID)
	}
	return release, nil
}

func (s *ProvisioningService) markPendingDeletion(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	release, err := s.holdLifecycle(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer release()
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	// The deletion sweep and a DELETE may both finish one deletion.
	if inst.Status == string(domain.StatusPendingDeletion) {
		return inst, nil
	}
	return s.scheduleHeld(ctx, inst, opts)
}

// scheduleHeld schedules a stopped project; the caller holds its lease and has just read the row.
func (s *ProvisioningService) scheduleHeld(ctx context.Context, inst *domain.DatabaseInstance, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	projectID := inst.ProjectID
	settled := settledStatus(inst)
	if inst.Status != settled {
		return nil, fmt.Errorf("%w: %s is %s after the pause", storage.ErrProjectStatusChanged, projectID, inst.Status)
	}
	if isProtected(inst) {
		return nil, fmt.Errorf("%w for %s", ErrDeletionProtected, projectID)
	}
	// Again: an app deployed or resumed while the database was being backed
	// up would otherwise serve through the whole grace period.
	if err := s.stopWorkloads(ctx, projectID); err != nil {
		return nil, err
	}
	inst.RollbackLog = s.removeFailedAddCluster(ctx, inst)
	return s.writePendingDeletion(ctx, inst, opts, settled, "")
}

// writePendingDeletion starts the grace period of a stopped project; step is what a cancel returns to.
func (s *ProvisioningService) writePendingDeletion(ctx context.Context, inst *domain.DatabaseInstance, opts DeprovisionOptions, expected, step string) (*domain.DatabaseInstance, error) {
	now := s.deletionClock()
	inst.Status = string(domain.StatusPendingDeletion)
	inst.CurrentStage = domain.StatusPendingDeletion
	inst.CurrentStep = step
	inst.DeletionDeleteBackups = opts.DeleteBackups != nil && *opts.DeleteBackups
	scheduledAt := now.UTC()
	inst.DeletionScheduledAt = &scheduledAt
	dueAt := now.Add(DeletionGracePeriod).UTC()
	inst.DeletionDueAt = &dueAt
	inst.UpdatedAt = &domain.FlexTime{Time: now}
	if err := s.store.UpdateIfStatus(inst, expected); err != nil {
		return nil, err
	}
	log.Printf("action=schedule_deletion project=%s due=%s delete_backups=%t",
		inst.ProjectID, inst.DeletionDueAt.Format(time.RFC3339), inst.DeletionDeleteBackups)
	s.stopWhatOpenedBeforeTheGrace(ctx, inst.ProjectID)
	s.forgetStoppedApps(ctx, inst.ProjectID)
	return inst, nil
}

// graceStopTimeout bounds the last stop, which the DELETE waits for: the apps are paused already, so it is short work.
const graceStopTimeout = 2 * time.Minute

// stopWhatOpenedBeforeTheGrace stops the project's workloads once more now it reads PENDING_DELETION: a pull request
// preview opened after the last stop looked and before the status turned would otherwise run the whole grace, and
// from now on none opens. A failure is logged: the grace stands, and the previews' sweep removes what stays.
func (s *ProvisioningService) stopWhatOpenedBeforeTheGrace(ctx context.Context, projectID string) {
	if s.workloads == nil {
		return
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), graceStopTimeout)
	defer cancel()
	if err := s.workloads.StopProjectWorkloads(stopCtx, projectID); err != nil {
		log.Printf("ERROR: stop %s once more after its deletion was scheduled: %v", projectID, err)
	}
}

// removeFailedAddCluster answers with the rollback log once it has tried to remove
// a failed add's cluster: nothing would use it through the grace period. A failure
// doesn't stop the DELETE; the sweep goes on trying. Backups are the grace period's.
func (s *ProvisioningService) removeFailedAddCluster(ctx context.Context, inst *domain.DatabaseInstance) string {
	if !inst.NoDatabase || inst.DeploymentMode != domain.ModeK8s || !failedAddRemovalFailed(inst) {
		return inst.RollbackLog
	}
	attemptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.rollbackRetries.limit())
	defer cancel()
	if err := s.removeAddedDatabase(attemptCtx, inst); err != nil {
		log.Printf("ERROR: remove the failed add's cluster of %s: %v", inst.ProjectID, err)
		return inst.RollbackLog
	}
	return rollbackLogWithCleanupDone(inst.RollbackLog, removeDatabaseCleanup(inst.Namespace))
}

// updatePendingChoice answers a repeated DELETE: the due date stands, and an
// explicit backup choice replaces the recorded one.
func (s *ProvisioningService) updatePendingChoice(ctx context.Context, inst *domain.DatabaseInstance, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	if opts.DeleteBackups == nil || *opts.DeleteBackups == inst.DeletionDeleteBackups {
		return inst, nil
	}
	if *opts.DeleteBackups && s.backupPurger == nil {
		return nil, ErrBackupPurgeNotConfigured
	}
	release, err := s.holdLifecycle(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	defer release()
	if inst, err = s.store.FindByProjectID(inst.ProjectID); err != nil || inst == nil {
		return nil, fmt.Errorf("%w: %v", ErrProjectNotFound, err)
	}
	if inst.Status != string(domain.StatusPendingDeletion) {
		return nil, fmt.Errorf("%w: %s is %s", storage.ErrProjectStatusChanged, inst.ProjectID, inst.Status)
	}
	inst.DeletionDeleteBackups = *opts.DeleteBackups
	s.sayWhetherALastBackupIsKept(ctx, inst)
	if err := s.store.UpdateIfStatus(inst, string(domain.StatusPendingDeletion)); err != nil {
		return nil, err
	}
	return inst, nil
}

// CancelDeletion ends a project's grace period. The project stays PAUSED (or goes
// back to an upgrade left open), with its disk, and deletion protection is turned back on. Its function runtime
// starts again; its apps stay paused, each resumed (or redeployed) on its own.
// A deleted project gave its plan slot up, so restoring it needs a free one.
func (s *ProvisioningService) CancelDeletion(ctx context.Context, projectID string) error {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	if inst, err := s.store.FindByProjectID(projectID); err != nil || inst == nil {
		return fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	release, err := s.holdLifecycle(ctx, projectID)
	if err != nil {
		return err
	}
	defer release()
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return fmt.Errorf("%w: %s", ErrProjectNotFound, projectID)
	}
	if inst.Status != string(domain.StatusPendingDeletion) {
		return fmt.Errorf("%w: %s is %s", ErrNotScheduledForDeletion, projectID, inst.Status)
	}
	// The write's guard first: a cancel it refuses starts nothing.
	if checker, ok := s.store.(storage.DeletionCancelChecker); ok {
		if err := checker.CheckDeletionCancel(ctx, projectID); err != nil {
			return err
		}
	}
	// The plan too: a project at its limit must not get its runtime back by calling cancel.
	limit, err := s.restoreSlotLimit(ctx, inst)
	if err != nil {
		return err
	}
	// Before the write, so a cancel whose runtime did not restart can be retried.
	if s.workloads != nil {
		if err := s.workloads.RestartFunctionRuntime(ctx, projectID); err != nil {
			return fmt.Errorf("restart the project's function runtime: %w", err)
		}
	}
	due := inst.DeletionDueAt
	s.clearScheduledDeletion(inst)
	return s.writeCancelledDeletion(ctx, inst, limit, due)
}

// restoreSlotLimit is the org's limit, refused early when the cancel needs a slot and none is free.
func (s *ProvisioningService) restoreSlotLimit(ctx context.Context, inst *domain.DatabaseInstance) (int, error) {
	limit, err := s.orgProjectLimitFor(ctx, inst.OrgID)
	if err != nil || limit <= 0 {
		return limit, err
	}
	err = s.checkRestoreSlot(ctx, inst, limit)
	if errors.Is(err, storage.ErrOrgProjectLimitReached) {
		return 0, s.restoreLimitError(inst.OrgID, limit, inst.DeletionDueAt)
	}
	return limit, err
}

// checkRestoreSlot asks the store whether the cancel's own write would find room: a project that still holds
// its slot, through another of its databases, needs no second one. A store that cannot say counts the org.
func (s *ProvisioningService) checkRestoreSlot(ctx context.Context, inst *domain.DatabaseInstance, limit int) error {
	if checker, ok := s.store.(storage.OrgSlotWriteChecker); ok {
		restored := inst.Clone()
		s.clearScheduledDeletion(restored)
		return checker.CheckUpdateWithinOrgLimit(ctx, restored, string(domain.StatusPendingDeletion), limit)
	}
	full, err := s.orgSlotsFull(inst.OrgID, limit)
	if err == nil && full {
		return storage.ErrOrgProjectLimitReached
	}
	return err
}

// clearScheduledDeletion puts the project back to what it was before the schedule.
func (s *ProvisioningService) clearScheduledDeletion(inst *domain.DatabaseInstance) {
	inst.Status = cancelledStatus(inst)
	inst.CurrentStage = domain.ProvisioningStage(inst.Status)
	if inst.NoDatabase {
		inst.CurrentStage = domain.StageCompleted
	}
	inst.DeletionScheduledAt = nil
	inst.DeletionDueAt = nil
	inst.DeletionDeleteBackups = false
	inst.DeletionHeldBy = ""
	if lacksLastBackup(inst.PauseBackupID) {
		inst.PauseBackupID, inst.FailureReason = "", ""
	}
	// The pause the schedule started with is the deletion's: a cancelled one must not refuse adds.
	inst.PauseReason = ""
	inst.DeletionProtection = boolPtr(true)
	inst.UpdatedAt = &domain.FlexTime{Time: s.deletionClock()}
}

// writeCancelledDeletion serves the sites again, then records the cancel, so a
// failed cancel can be retried.
func (s *ProvisioningService) writeCancelledDeletion(ctx context.Context, inst *domain.DatabaseInstance, limit int, due *time.Time) error {
	// Before the write, like the runtime, so a failed cancel can be retried.
	if err := s.routeSites(ctx, inst.ProjectID); err != nil {
		s.takeBackFailedCancel(ctx, inst.ProjectID)
		return err
	}
	if err := s.store.UpdateIfStatusWithinOrgLimit(inst, string(domain.StatusPendingDeletion), limit); err != nil {
		s.takeBackFailedCancel(ctx, inst.ProjectID)
		if errors.Is(err, storage.ErrOrgProjectLimitReached) {
			return s.restoreLimitError(inst.OrgID, limit, due)
		}
		return err
	}
	log.Printf("action=cancel_deletion project=%s", inst.ProjectID)
	return nil
}

func (s *ProvisioningService) routeSites(ctx context.Context, projectID string) error {
	if s.siteRouter == nil {
		return nil
	}
	if err := s.siteRouter.RouteProjectSites(ctx, projectID); err != nil {
		return fmt.Errorf("serve the project's sites again: %w", err)
	}
	return nil
}

// takeBackFailedCancel takes the sites offline and stops the runtime again: the project is still scheduled.
func (s *ProvisioningService) takeBackFailedCancel(ctx context.Context, projectID string) {
	ctx = context.WithoutCancel(ctx)
	if s.siteRouter != nil {
		if err := s.siteRouter.UnrouteProjectSites(ctx, projectID); err != nil {
			log.Printf("action=cancel_deletion project=%s status=sites_left_routed err=%v", projectID, err)
		}
	}
	if s.workloads != nil {
		// Bounded like the grace's last stop: the cancel holds the project's lifecycle lock while it waits.
		stopCtx, cancel := context.WithTimeout(ctx, graceStopTimeout)
		defer cancel()
		if err := s.workloads.StopProjectWorkloads(stopCtx, projectID); err != nil {
			log.Printf("action=cancel_deletion project=%s status=runtime_left_running err=%v", projectID, err)
		}
	}
}

// DeletionSweepReport lists what one pass of RunDueDeletions did.
type DeletionSweepReport struct {
	Deleted []string
	Failed  []string
}

// RunDueDeletions hard-deletes every project whose grace period has ended,
// and retries a scheduled deletion whose teardown stopped part way.
func (s *ProvisioningService) RunDueDeletions(ctx context.Context) DeletionSweepReport {
	var report DeletionSweepReport
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("deletion sweep: list projects: %v", err)
		return report
	}
	now := s.deletionClock()
	var due []*domain.DatabaseInstance
	for _, inst := range all {
		if deletionDue(inst, now) {
			due = append(due, inst)
		}
	}
	// Dependants first: a source waits for its replicas, a project's own database for those added to it.
	for _, inst := range s.DeletionOrder(ctx, due) {
		err := s.DeprovisionWithOptions(ctx, inst.ProjectID, DeprovisionOptions{dueAt: &now})
		switch {
		case err == nil:
			report.Deleted = append(report.Deleted, inst.ProjectID)
		case errors.Is(err, ErrProjectOperationRunning), errors.Is(err, ErrProjectNotFound),
			errors.Is(err, ErrDeletionNotDue), errors.Is(err, storage.ErrProjectHeldByAccountDeletion):
			// Another replica or a caller holds it, it is already gone, it
			// was cancelled or rescheduled since the list was read, or a
			// cancelled account deletion is still bringing it back.
		case errors.Is(err, ErrSourceHasReplicas), errors.Is(err, ErrDatabaseHoldsProjectApps), errors.Is(err, ErrDatabaseHoldsApps):
			// A replica that is not due yet, or a sibling whose teardown has not started, holds it: it
			// stays scheduled, and a later pass finds it free.
			log.Printf("deletion sweep: %s waits for what depends on it: %v", inst.ProjectID, err)
			s.recordDeletionHold(inst.ProjectID, err)
		default:
			log.Printf("deletion sweep: %s: %v", inst.ProjectID, err)
			report.Failed = append(report.Failed, inst.ProjectID)
		}
	}
	s.sweepDueContainers(ctx, now, &report)
	s.scheduleRecordedDeletions(ctx, all)
	return report
}

// recordDeletionHold leaves on the row the sibling that keeps its due deletion from starting, so the API
// and the Studio show why it waits. Starting the teardown, or cancelling it, clears it.
func (s *ProvisioningService) recordDeletionHold(projectID string, err error) {
	var inNamespace *storage.AppsNamespaceHeldError
	var withApps *storage.DatabaseHoldsAppsError
	recorder, ok := s.store.(storage.DeletionHoldRecorder)
	heldBy := ""
	switch {
	case errors.As(err, &inNamespace):
		heldBy = inNamespace.HeldBy
	case errors.As(err, &withApps):
		heldBy = withApps.HeldBy
	}
	if !ok || heldBy == "" {
		return
	}
	if err := recorder.RecordDeletionHeldBy(projectID, heldBy); err != nil {
		log.Printf("deletion sweep: record that %s waits for %s: %v", projectID, heldBy, err)
	}
}

// deletionDue reports whether the sweep owes this project its hard delete: its
// grace period is over, or a teardown the schedule started has stopped
// (including at the backup purge, which no owner is left to retry).
func deletionDue(inst *domain.DatabaseInstance, now time.Time) bool {
	if inst.DeletionDueAt == nil || inst.DeletionDueAt.After(now) {
		return false
	}
	return inst.Status == string(domain.StatusPendingDeletion) || domain.IsDeletionStatus(inst.Status)
}

// recordRetainedBackups is the teardown step that dates a kept backup set for
// purging. Without a backup target no backups were ever written, so there is
// nothing to record.
func (s *ProvisioningService) recordRetainedBackups(_ context.Context, inst *domain.DatabaseInstance) error {
	if _, ok := s.BackupStorage(); !ok {
		return nil
	}
	if s.backupPurger == nil {
		return fmt.Errorf("record retained backups for %s: %w", inst.ProjectID, ErrBackupPurgeNotConfigured)
	}
	now := s.deletionClock()
	return s.retainedBackups.RecordRetainedBackups(storage.RetainedBackup{
		ProjectID:      inst.ProjectID,
		OrgID:          inst.OrgID,
		DeploymentMode: inst.DeploymentMode,
		DeletedAt:      now,
		PurgeAfter:     now.Add(RetainedBackupPeriod),
	})
}

// RetainedBackupSweepReport lists what one pass of PurgeDueRetainedBackups did.
type RetainedBackupSweepReport struct {
	Purged []string
	Failed []string
}

// PurgeDueRetainedBackups deletes the kept backups of every deleted project
// whose retention has ended. A failed purge keeps its record for the next pass.
func (s *ProvisioningService) PurgeDueRetainedBackups(ctx context.Context) RetainedBackupSweepReport {
	var report RetainedBackupSweepReport
	if s.retainedBackups == nil {
		return report
	}
	due, err := s.retainedBackups.DueRetainedBackups(s.deletionClock())
	if err != nil {
		log.Printf("retained backup sweep: list: %v", err)
		return report
	}
	for _, kept := range due {
		if err := s.purgeRetained(ctx, kept); err != nil {
			log.Printf("retained backup sweep: %s: %v", kept.ProjectID, err)
			report.Failed = append(report.Failed, kept.ProjectID)
			continue
		}
		report.Purged = append(report.Purged, kept.ProjectID)
	}
	return report
}

func (s *ProvisioningService) purgeRetained(ctx context.Context, kept storage.RetainedBackup) error {
	if s.backupPurger == nil {
		return ErrBackupPurgeNotConfigured
	}
	deleted, err := s.backupPurger.PurgeRetained(ctx, kept)
	if err != nil && !errors.Is(err, ErrNoBackupsForMode) {
		return err
	}
	log.Printf("action=purge_retained_backups project=%s deleted=%d", kept.ProjectID, deleted)
	return s.retainedBackups.DeleteRetainedBackups(kept.ProjectID)
}

// deleteProjectRecord removes the row. It runs last: until it does, the
// project remains visible as DELETING with everything needed to retry.
func (s *ProvisioningService) deleteProjectRecord(_ context.Context, inst *domain.DatabaseInstance) error {
	return s.store.Delete(inst.ProjectID)
}
