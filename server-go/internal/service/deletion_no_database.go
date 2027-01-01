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

// A project without a database has nothing to pause: its deletion stops the apps and the sites and begins the grace
// period at once, which keeps its files, stopped apps and settings.

// shortWorkWait is how long a deletion waits for other work on the project to end, asked every shortWorkAsk. It used
// to stop the apps first, and short work was over by then. Variables so that tests need not wait it out.
var (
	shortWorkWait = 20 * time.Second
	shortWorkAsk  = 500 * time.Millisecond
)

// scheduleWithoutDatabase takes the project's lease before anything stops: a deletion refused because the project is
// in use, or whose caller is gone by then, has stopped nothing. Once it holds the lease, its caller may leave.
func (s *ProvisioningService) scheduleWithoutDatabase(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	ctx = watchLease(ctx)
	release, err := s.holdAfterShortWork(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx = context.WithoutCancel(ctx)
	inst, err := foundProject(s.store, projectID)
	if err != nil {
		return nil, err
	}
	// Another click may have scheduled it while this one waited.
	if inst.Status == string(domain.StatusPendingDeletion) {
		return inst, nil
	}
	if err := s.refuseBeforeTheStop(ctx, inst); err != nil {
		return nil, err
	}
	if err := s.recordBareDeletion(ctx, inst, opts); err != nil {
		return nil, s.afterFailedRecord(ctx, projectID, err)
	}
	scheduled, err := s.stopAndSchedule(ctx, projectID, opts)
	if err != nil {
		return nil, s.giveBareDeletionBack(ctx, projectID, err)
	}
	return scheduled, nil
}

// bareDeletionRecorded reports a project without a database whose deletion is on record and not yet scheduled: it
// reads ACTIVE, since there is nothing to pause. InterruptedWork finishes it when its server is lost.
func bareDeletionRecorded(inst *domain.DatabaseInstance) bool {
	return awaitsNoWork(inst) && inst.PauseReason == PauseReasonDeletion && inst.DeletionScheduledAt != nil
}

// StopsForDeletion reports a project that reads ACTIVE while it is being stopped for its deletion.
func StopsForDeletion(inst *domain.DatabaseInstance) bool { return bareDeletionRecorded(inst) }

// recordBareDeletion writes the deletion down before anything stops.
func (s *ProvisioningService) recordBareDeletion(ctx context.Context, inst *domain.DatabaseInstance, opts DeprovisionOptions) error {
	now := s.deletionClock()
	at := now.UTC()
	inst.PauseReason, inst.DeletionScheduledAt = PauseReasonDeletion, &at
	inst.DeletionDeleteBackups = opts.DeleteBackups != nil && *opts.DeleteBackups
	inst.UpdatedAt = &domain.FlexTime{Time: now}
	return whileHeld(ctx, func() error { return s.store.UpdateIfStatus(inst, string(domain.StatusActive)) })
}

// afterFailedRecord looks whether the record stands after all: a write can be done and only its answer lost. Where
// nobody can tell, the delete does not say that nothing happened.
func (s *ProvisioningService) afterFailedRecord(ctx context.Context, projectID string, cause error) error {
	inst, err := foundProject(s.store, projectID)
	switch {
	case err != nil && !errors.Is(err, ErrProjectNotFound):
		return fmt.Errorf(wrappedPair, ErrDeletionStopFailed, cause)
	case err == nil && bareDeletionRecorded(inst):
		return s.giveBareDeletionBack(ctx, projectID, cause)
	}
	return cause
}

// stopAndSchedule stops a recorded project and begins its grace period.
func (s *ProvisioningService) stopAndSchedule(ctx context.Context, projectID string, opts DeprovisionOptions) (*domain.DatabaseInstance, error) {
	inst, err := s.stopAndRead(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return s.scheduleHeld(ctx, inst, opts)
}

// giveBareDeletionBack starts what ran and takes the record away, in this order: a server lost in between leaves the
// record, and the deletion is finished. So is one that cannot be taken back, and one of an account being deleted.
func (s *ProvisioningService) giveBareDeletionBack(ctx context.Context, projectID string, cause error) error {
	goesOn := fmt.Errorf("%w: %w: %w", ErrDeletionStopFailed, ErrDeletionContinues, cause)
	// The record stands, and whoever holds the project now finishes it: an account's deletion must still know it as its own.
	if leaseLost(ctx) != nil || ctx.Err() != nil {
		return goesOn
	}
	if pauses, ok := s.deletionPauser.(*PauseService); ok && pauses.accountIsLeaving(projectID) {
		return goesOn
	}
	// What failed may have changed the copy in hand.
	inst, err := foundProject(s.store, projectID)
	if err != nil {
		log.Printf("ERROR: read %s to take its deletion back: %v", projectID, err)
		return goesOn
	}
	// Scheduled after all, and only the answer was lost.
	if inst.Status == string(domain.StatusPendingDeletion) {
		return goesOn
	}
	// A record alone may be gone while the apps are down: the owner's own change wrote over it.
	if !awaitsNoWork(inst) {
		return cause
	}
	if err := s.startAndDropRecord(ctx, projectID); err != nil {
		log.Printf("ERROR: take the deletion of %s back: %v", projectID, err)
		return goesOn
	}
	return cause
}

// startAndDropRecord starts what ran, then reads the project once more: starting takes a while, and the write is the
// whole row.
func (s *ProvisioningService) startAndDropRecord(ctx context.Context, projectID string) error {
	s.restoreServing(ctx, projectID)
	inst, err := foundProject(s.store, projectID)
	if err != nil || !bareDeletionRecorded(inst) {
		return err
	}
	inst.PauseReason = ""
	forgetDeletionRequest(inst)
	inst.UpdatedAt = &domain.FlexTime{Time: s.deletionClock()}
	return whileHeld(ctx, func() error { return s.store.UpdateIfStatus(inst, string(domain.StatusActive)) })
}

// holdBareDeletion takes the lease of a project whose deletion is recorded and reads it again; nil when it no longer is.
func (s *ProvisioningService) holdBareDeletion(ctx context.Context, projectID string, op ProjectOperation) (*domain.DatabaseInstance, func(), error) {
	release, err := s.holdLifecycleFor(ctx, projectID, op)
	if err != nil {
		return nil, nil, err
	}
	inst, err := foundProject(s.store, projectID)
	if err != nil || !bareDeletionRecorded(inst) {
		release()
		return nil, func() {
			// Empty on purpose: the lease was given back just above, so the caller has nothing to release.
		}, err
	}
	return inst, release, nil
}

// recordedStopLimit bounds the stop of a recorded deletion: the pass that finishes it has other projects to see to. A
// variable so that tests need not wait it out.
var recordedStopLimit = graceStopTimeout

// finishBareDeletion ends a recorded deletion whose server was lost. One refused for good, or whose apps do not stop
// in time, is given back.
func (s *ProvisioningService) finishBareDeletion(ctx context.Context, projectID string) error {
	ctx = watchLease(ctx)
	inst, release, err := s.holdBareDeletion(ctx, projectID, OperationDeletion)
	if err != nil || inst == nil {
		return err
	}
	defer release()
	if err := s.refuseBeforeTheStop(ctx, inst); err != nil {
		if refusedForGood(err) {
			return s.giveBareDeletionBack(ctx, projectID, err)
		}
		return err
	}
	deleteBackups := inst.DeletionDeleteBackups
	stopCtx, cancel := context.WithTimeout(ctx, recordedStopLimit)
	defer cancel()
	if _, err := s.stopAndSchedule(stopCtx, projectID, DeprovisionOptions{DeleteBackups: &deleteBackups}); err != nil {
		return s.giveBareDeletionBack(ctx, projectID, err)
	}
	return nil
}

// refusedForGood tells a refusal from a question nobody could answer just now.
func refusedForGood(err error) bool {
	var held *storage.AppsNamespaceHeldError
	return errors.Is(err, ErrDeletionProtected) || errors.As(err, &held)
}

// dropBareDeletion takes back a recorded deletion that a cancelled account deletion asked for.
func (s *ProvisioningService) dropBareDeletion(ctx context.Context, projectID string) error {
	ctx = watchLease(ctx)
	inst, release, err := s.holdBareDeletion(ctx, projectID, OperationDeletionChange)
	if err != nil || inst == nil {
		return err
	}
	defer release()
	return s.startAndDropRecord(ctx, projectID)
}

// stopAndRead stops the project for its deletion and reads it again: its owner may have protected it meanwhile, and
// the schedule writes the whole row.
func (s *ProvisioningService) stopAndRead(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	if err := s.stopForDeletion(ctx, projectID); err != nil {
		return nil, err
	}
	return foundProject(s.store, projectID)
}

// refuseBeforeTheStop says under the lease what scheduling would refuse after the apps are down.
func (s *ProvisioningService) refuseBeforeTheStop(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !awaitsNoWork(inst) {
		return fmt.Errorf("%w: %s is now %s", storage.ErrProjectStatusChanged, inst.ProjectID, inst.Status)
	}
	if isProtected(inst) {
		return fmt.Errorf(errForProjectFmt, ErrDeletionProtected, inst.ProjectID)
	}
	return s.refuseWhileOthersDependOn(ctx, inst)
}

// awaitsNoWork reports a project that still has no database and builds none.
func awaitsNoWork(inst *domain.DatabaseInstance) bool {
	return inst.NoDatabase && inst.Status == string(domain.StatusActive)
}

// holdAfterShortWork is holdLifecycle asked again while short work has the project. A project that builds its
// database is busy for long, and its caller is told at once.
func (s *ProvisioningService) holdAfterShortWork(ctx context.Context, projectID string) (func(), error) {
	waitCtx, stop := context.WithTimeout(ctx, shortWorkWait)
	defer stop()
	for {
		release, err := s.holdLifecycle(ctx, projectID)
		if !errors.Is(err, ErrProjectOperationRunning) {
			return release, err
		}
		if inst, readErr := s.store.FindByProjectID(projectID); readErr != nil || inst == nil || !awaitsNoWork(inst) {
			return nil, err
		}
		select {
		case <-waitCtx.Done():
			log.Printf("action=schedule_deletion project=%s status=busy", projectID)
			return nil, err
		case <-time.After(shortWorkAsk):
		}
	}
}
