package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A DELETE that records the deletion and then meets a failure goes on by itself (EXC-1212): the pause sweep
// finishes the stop and the deletion sweep schedules the project. A Resume takes the deletion back.

// ErrDeletionContinues comes with ErrDeletionStopFailed when the platform finishes the deletion by itself.
var ErrDeletionContinues = errors.New("the deletion goes on by itself")

// errPauseForDeletionRetrying is what the project says while the platform retries a deletion's stop.
var errPauseForDeletionRetrying error = &automaticRetry{ErrPauseNotObserved,
	"the project is not yet stopped for its deletion; we are retrying automatically and then schedule the deletion"}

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
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return fmt.Errorf(namedFormat, ErrProjectNotFound, projectID)
	}
	at := s.deletionClock().UTC()
	inst.DeletionScheduledAt = &at
	inst.DeletionDeleteBackups = opts.DeleteBackups != nil && *opts.DeleteBackups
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
	return fmt.Errorf("%w: %w: %w", ErrDeletionStopFailed, ErrDeletionContinues, err)
}

// scheduleRecordedDeletions schedules the deletions whose stop finished after their DELETE had failed.
func (s *ProvisioningService) scheduleRecordedDeletions(ctx context.Context, all []*domain.DatabaseInstance) {
	for _, inst := range all {
		if inst.Status != string(domain.StatusPaused) || !deletionRecorded(inst) || isProtected(inst) {
			continue
		}
		deleteBackups := inst.DeletionDeleteBackups
		_, err := s.markPendingDeletion(ctx, inst.ProjectID, DeprovisionOptions{DeleteBackups: &deleteBackups})
		if err != nil && !errors.Is(err, ErrProjectOperationRunning) {
			log.Printf("deletion sweep: schedule the recorded deletion of %s: %v", inst.ProjectID, err)
		}
	}
}
