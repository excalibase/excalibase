package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// appsStopper stops what a project serves besides its database; nil for a pause that is not a deletion's.
type appsStopper func(context.Context) error

// PauseForDeletion is the pause a scheduled deletion starts with (EXC-946). The deletion is recorded first:
// PAUSING, or the pause reason of a project already PAUSED, in the write the store refuses while a database
// beside the project's own stays. stopApps runs next, before the backup, so a refused pause has stopped
// nothing. A stopApps that fails puts the row back as it was.
func (s *PauseService) PauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error) error {
	ctx = context.WithoutCancel(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	run, err := s.beginPause(ctx, projectID, PauseReasonDeletion, nil, stopApps)
	if err != nil || run == nil {
		return err
	}
	return run()
}

// StartPauseForDeletion is PauseForDeletion answered once the apps are stopped; the rest runs as StartPause's.
func (s *PauseService) StartPauseForDeletion(ctx context.Context, projectID string, stopApps func(context.Context) error,
	done func(error)) (bool, error) {
	ctx = context.WithoutCancel(ctx)
	run, err := s.beginPause(ctx, projectID, PauseReasonDeletion, nil, stopApps)
	if err != nil || run == nil {
		return false, err
	}
	s.startInBackground(run, done)
	return true, nil
}

// StopOpenUpgrade stops a project whose major upgrade is left open, for its
// deletion grace period. The run took its backup, and the database may not be up
// to take another. The caller holds the project's lease and keeps its status.
func (s *PauseService) StopOpenUpgrade(ctx context.Context, inst *domain.DatabaseInstance) error {
	pauser, ok := s.pauserFor(inst)
	if !ok {
		return ErrPauseUnsupported
	}
	_, err := s.stopServing(ctx, pauser, inst)
	return err
}

// enterPausing records the in-flight state. The one-way DELETING door is a
// stop signal: a teardown that claimed the project owns its resources now.
func (s *PauseService) enterPausing(ctx context.Context, inst *domain.DatabaseInstance, reason string, stopApps appsStopper) error {
	before := *inst
	inst.Status = string(domain.StatusPausing)
	inst.PauseReason = reason
	// A retry keeps the step of a stop already asked for: a backup that fails now must not forget it.
	if before.Status != string(domain.StatusPausing) || !stopWasAsked(before.CurrentStep) {
		inst.CurrentStep = pauseStepStopReplication
	}
	inst.FailureReason = ""
	if err := s.persist(ctx, inst); err != nil {
		return err
	}
	return s.stopAppsOrPutBack(ctx, inst.Status, &before, stopApps)
}

// recordDeletionOnPaused records a deletion on a project already PAUSED, which no add passes, before its apps stop.
func (s *PauseService) recordDeletionOnPaused(ctx context.Context, inst *domain.DatabaseInstance, stopApps appsStopper) error {
	if stopApps == nil || inst.Status != string(domain.StatusPaused) {
		return nil
	}
	before := *inst
	inst.PauseReason = PauseReasonDeletion
	if err := s.persistFrom(ctx, inst, inst.Status); err != nil {
		return err
	}
	return s.stopAppsOrPutBack(ctx, inst.Status, &before, stopApps)
}

// stopAppsOrPutBack runs stopApps once the deletion is recorded; when the apps did not stop, the row goes back
// to what it was before, so nothing is left recorded for a deletion that was not scheduled.
func (s *PauseService) stopAppsOrPutBack(ctx context.Context, recorded string, before *domain.DatabaseInstance, stopApps appsStopper) error {
	if stopApps == nil {
		return nil
	}
	stopErr := stopApps(ctx)
	if leaseLost(ctx) != nil {
		return errors.Join(stopErr, errLeaseLost)
	}
	if stopErr == nil {
		return nil
	}
	restored := *before
	forgetDeletionRequest(&restored)
	if err := s.persistFrom(ctx, &restored, recorded); err != nil {
		return errors.Join(stopErr, fmt.Errorf("put %s back after its apps did not stop: %w", restored.ProjectID, err))
	}
	// A project already paused had its apps running beside its stopped database.
	if restored.Status == string(domain.StatusActive) || restored.Status == string(domain.StatusPaused) {
		s.tellDeletionDropped(ctx, restored.ProjectID)
	}
	return stopErr
}
