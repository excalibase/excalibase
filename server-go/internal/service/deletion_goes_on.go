package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A DELETE that records the deletion and then meets a failure goes on by itself (EXC-1212): the pause sweep
// finishes the stop and the deletion sweep schedules the project. A Resume takes the deletion back.

// ErrDeletionContinues comes with ErrDeletionStopFailed when the platform finishes the deletion by itself.
var ErrDeletionContinues = errors.New("the deletion goes on by itself")

// DeletionContinuesNotice is what the customer reads while a deletion that stopped part way is finished. It
// names no time: the pause sweep retries the stop until it works.
const DeletionContinuesNotice = "The deletion has started and goes on by itself. When the project is stopped, " +
	"it is scheduled for deletion, and you can cancel for 7 days."

// deletionAppRestorer is the part of the workload stopper that remembers which apps a deletion paused.
type deletionAppRestorer interface {
	MarkAppsForDeletion(ctx context.Context, projectID string) error
	ResumeAppsStoppedForDeletion(ctx context.Context, projectID string) error
	LeaveAppsToTheirOwner(ctx context.Context, projectID string) error
}

// DeletionDroppedReason is what a project says when its deletion was given up because the backup before it failed.
const DeletionDroppedReason = "The project was not deleted: the backup taken before the deletion did not complete. " +
	"The apps that were running are being started again; check them, then delete again."

var errDeletionDropped error = &automaticRetry{ErrPauseBackupNotCompleted, DeletionDroppedReason}

// errPauseForDeletionRetrying is what the project says while the platform retries a deletion's stop.
var errPauseForDeletionRetrying error = &automaticRetry{ErrPauseNotObserved, DeletionContinuesNotice}

// pauseRetryingError is what a pause that stopped part way says.
func pauseRetryingError(reason string) error {
	if reason == PauseReasonDeletion {
		return errPauseForDeletionRetrying
	}
	return ErrPauseRetrying
}

// recordDeletionRequest writes what the customer asked for before anything stops. The pause reason says a
// deletion is under way only once its stop is recorded, so this alone changes nothing.
func (s *ProvisioningService) recordDeletionRequest(projectID string, opts DeprovisionOptions) error {
	inst, err := foundProject(s.store, projectID)
	if err != nil {
		return err
	}
	at := s.deletionClock().UTC()
	if first := s.keptAccountRequest(inst); first != nil {
		at = *first
	}
	inst.DeletionScheduledAt = &at
	inst.DeletionDeleteBackups = opts.DeleteBackups != nil && *opts.DeleteBackups
	recordLastBackupChoice(inst, opts.WithoutLastBackup)
	if narrow, ok := s.store.(storage.DeletionRequestRecorder); ok {
		return narrow.RecordDeletionRequest(inst)
	}
	return s.store.UpdateIfStatus(inst, inst.Status)
}

// deletionRecorded reports a project whose deletion was asked for and whose stop was recorded, not yet scheduled.
func deletionRecorded(inst *domain.DatabaseInstance) bool {
	if inst.PauseReason != PauseReasonDeletion || inst.DeletionScheduledAt == nil {
		return false
	}
	return inst.Status == string(domain.StatusPausing) || inst.Status == string(domain.StatusPaused)
}

// orGoesOn says that a failed schedule is finished by the platform, when it is.
func (s *ProvisioningService) orGoesOn(projectID string, err error) error {
	inst, readErr := s.store.FindByProjectID(projectID)
	if readErr != nil || inst == nil || !deletionRecorded(inst) {
		return err
	}
	// This order never had its turn, and the one before it failed: the slow sweep may take hours.
	if inst.FailureReason != "" && (errors.Is(err, ErrProjectOperationRunning) || errors.Is(err, storage.ErrPoolBusy)) {
		return err
	}
	return fmt.Errorf("%w: %w: %w", ErrDeletionStopFailed, ErrDeletionContinues, err)
}

// scheduleRecordedDeletions schedules the deletions whose stop finished after their DELETE had failed. It runs
// last in the deletion sweep, gives each project a limit and ends with the sweep's context.
func (s *ProvisioningService) scheduleRecordedDeletions(ctx context.Context, listed []*domain.DatabaseInstance) {
	for _, inst := range listed {
		if ctx.Err() != nil {
			return
		}
		finish := s.scheduleRecordedDeletion
		if bareDeletionRecorded(inst) {
			finish = s.finishBareDeletion
		} else if inst.Status != string(domain.StatusPaused) || !deletionRecorded(inst) {
			continue
		}
		if err := finish(ctx, inst.ProjectID); err != nil && !errors.Is(err, ErrProjectOperationRunning) {
			log.Printf("deletion sweep: schedule the recorded deletion of %s: %v", inst.ProjectID, err)
		}
	}
}

// scheduleRecordedDeletion reads the row again under the lease: since it was listed the customer may have resumed
// the project, which takes the deletion back, and it may be paused again for another reason.
func (s *ProvisioningService) scheduleRecordedDeletion(ctx context.Context, projectID string) error {
	ctx, cancel := context.WithTimeout(watchLease(ctx), graceStopTimeout)
	defer cancel()
	release, err := s.holdLifecycle(ctx, projectID)
	if err != nil {
		return err
	}
	defer release()
	inst, err := foundProject(s.store, projectID)
	if err != nil {
		return err
	}
	if inst.Status != string(domain.StatusPaused) || !deletionRecorded(inst) {
		return nil
	}
	deleteBackups := inst.DeletionDeleteBackups
	_, err = s.scheduleHeld(ctx, inst, DeprovisionOptions{DeleteBackups: &deleteBackups})
	return err
}

// ErrDeletionUnderWay refuses a pause while a deletion's own stop is unfinished: it would take its place.
var ErrDeletionUnderWay = errors.New("the project is being deleted and cannot be paused now; resume it to keep it")

// deletionUnderWay is the refusal of a pause, for any reason but the deletion's, while its stop is unfinished.
func deletionUnderWay(inst *domain.DatabaseInstance, reason string) error {
	if reason != PauseReasonDeletion && inst.Status == string(domain.StatusPausing) && deletionRecorded(inst) {
		return ErrDeletionUnderWay
	}
	return nil
}

// forgetDeletionRequest clears what a refused deletion had recorded.
func forgetDeletionRequest(inst *domain.DatabaseInstance) {
	inst.DeletionScheduledAt, inst.DeletionDeleteBackups = nil, false
}

// deletionDropReporter tells when a deletion it was stopping a project for is given up (PauseService).
type deletionDropReporter interface {
	OnDeletionDropped(func(context.Context, string))
}

// restoreServing brings back the sites, the function runtime and the apps that ran of a project that was taken
// offline for a deletion that did not happen.
func (s *ProvisioningService) restoreServing(ctx context.Context, projectID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), graceStopTimeout)
	defer cancel()
	if s.siteRouter != nil {
		if err := s.siteRouter.RouteProjectSites(ctx, projectID); err != nil {
			log.Printf("ERROR: serve the sites of %s again: %v", projectID, err)
		}
	}
	if s.workloads != nil {
		if err := s.workloads.RestartFunctionRuntime(ctx, projectID); err != nil {
			log.Printf("ERROR: restart the function runtime of %s: %v", projectID, err)
		}
	}
	if apps, ok := s.workloads.(deletionAppRestorer); ok {
		if err := apps.ResumeAppsStoppedForDeletion(ctx, projectID); err != nil {
			log.Printf("ERROR: start the apps of %s again: %v", projectID, err)
		}
	}
}

// stopForDeletion is stopWorkloads for a deletion that may yet be given up: it records which apps ran first.
func (s *ProvisioningService) stopForDeletion(ctx context.Context, projectID string) error {
	if apps, ok := s.workloads.(deletionAppRestorer); ok {
		if err := apps.MarkAppsForDeletion(ctx, projectID); err != nil {
			return fmt.Errorf("%w: record the running apps: %w", ErrDeletionStopFailed, err)
		}
	}
	return s.stopWorkloads(ctx, projectID)
}

// leaveStoppedApps keeps the record of a scheduled deletion's apps: a cancel names them and starts none.
func (s *ProvisioningService) leaveStoppedApps(ctx context.Context, projectID string) {
	if apps, ok := s.workloads.(deletionAppRestorer); ok {
		if err := apps.LeaveAppsToTheirOwner(ctx, projectID); err != nil {
			log.Printf("ERROR: keep the record of the apps of %s a deletion paused: %v", projectID, err)
		}
	}
}

// OnDeletionDropped registers what runs when a deletion is given up: a backup that failed, or a Resume.
func (s *PauseService) OnDeletionDropped(dropped func(context.Context, string)) {
	s.deletionDropped = dropped
}

func (s *PauseService) tellDeletionDropped(ctx context.Context, projectID string) {
	if s.deletionDropped != nil {
		s.deletionDropped(ctx, projectID)
	}
}

// backToRunning records a pause that stopped before anything did: the project runs, and a deletion's is given up.
func backToRunning(inst *domain.DatabaseInstance) (clientErr error, deletionDropped bool) {
	clientErr, deletionDropped = ErrPauseBackupNotCompleted, inst.PauseReason == PauseReasonDeletion
	if deletionDropped {
		clientErr, inst.DeletionScheduledAt, inst.DeletionDeleteBackups = errDeletionDropped, nil, false
	}
	inst.Status, inst.PauseReason = string(domain.StatusActive), ""
	return clientErr, deletionDropped
}

// pauseReasonDeletionTakenBack stands on a project while the resume that took its deletion back runs, so a server
// that finishes the resume of a stopped one starts the apps and sites again too. ACTIVE clears it.
const pauseReasonDeletionTakenBack = "deletion_taken_back"

// takeDeletionBack clears a recorded deletion from a project being resumed, and reports that there was one.
func takeDeletionBack(inst *domain.DatabaseInstance) bool {
	if !deletionRecorded(inst) {
		return inst.PauseReason == pauseReasonDeletionTakenBack
	}
	inst.PauseReason, inst.DeletionScheduledAt, inst.DeletionDeleteBackups = pauseReasonDeletionTakenBack, nil, false
	return true
}

// ResumeOffered reports a project the customer can be offered a resume of, judged on the row alone: paused, or
// stopped part way by a run that has ended and told them to resume. A run still under way has said nothing yet.
func ResumeOffered(inst *domain.DatabaseInstance) bool {
	if inst.Status == string(domain.StatusPaused) {
		return true
	}
	return inst.Status == string(domain.StatusPausing) && inst.FailureReason != "" &&
		(deletionRecorded(inst) || toldToResume(inst))
}

// resumable decides whether a resume has work to do, from observation rather
// than from the label. PAUSED and RESUMING are plainly resumable. PAUSING is
// the interesting one: a pause that failed after the database was already
// down leaves that label on a project whose workload is stopped, and without
// asking the provisioner there is no way to tell it from a pause that failed
// before anything was stopped — which must not be "resumed" into starting a
// database that never went away. The exceptions, stopped or not, are where the
// customer is told to resume: a deletion that is unfinished or left to them, and
// a pause that could not be backed up after the stop may have been asked for.
func (s *PauseService) resumable(ctx context.Context, pauser provisioner.Pauser, inst *domain.DatabaseInstance) (bool, error) {
	if deletionRecorded(inst) {
		return true, nil
	}
	switch inst.Status {
	case string(domain.StatusPaused), string(domain.StatusResuming):
		return true, nil
	case string(domain.StatusPausing):
		if toldToResume(inst) {
			return true, nil
		}
		stopped, err := pauser.WorkloadStopped(ctx, inst.Namespace, inst.Infra.ClusterName)
		if err != nil {
			return false, fmt.Errorf("read workload state for %s: %w", inst.ProjectID, err)
		}
		return stopped, nil
	default:
		return false, nil
	}
}
