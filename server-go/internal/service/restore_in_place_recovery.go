package service

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1171: an in-place restore holds the project's lease while its row reads
// RESTORING at the replacing step. Such a row whose lease nobody holds is a run
// that ended without recording how: its process stopped, or its writes failed.

// RecoverInterruptedInPlaceRestores marks those projects stopped, which lets
// the customer restore again. Whether the database holds what was asked for,
// with its passwords and replication back, was known only to the run that is
// gone, so it turns none ACTIVE but one whose run had recorded that it was
// opening the database (EXC-1370): all of that is done before the record.
func (s *ProvisioningService) RecoverInterruptedInPlaceRestores(ctx context.Context) []string {
	if s.older.mayRemove(ctx) != nil {
		return nil
	}
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list projects to recover interrupted in-place restores: %v", err)
		return nil
	}
	var recovered []string
	captureStillDown := map[string]bool{}
	for _, inst := range all {
		// Whatever its status: a deletion can be cancelled and a pause ends.
		// Marked stopped before it is opened: a run that only lost its lease
		// then finds the row no longer its own, and replaces nothing.
		open := leftStopped(inst)
		if replacingDatabase(inst) && s.stopInterruptedRestore(ctx, inst.ProjectID) {
			recovered = append(recovered, inst.ProjectID)
		}
		if open {
			s.resumeAbandonedWrites(ctx, inst.ProjectID)
		}
		s.finishOpening(ctx, inst.ProjectID)
		if captureLeftDown(inst) && s.repairCapture(ctx, inst.ProjectID) {
			captureStillDown[inst.ProjectID] = true
		}
	}
	s.restoreAlert(func(a RestoreAlerter) { a.CaptureRunning(ctx, captureStillDown) })
	return recovered
}

func replacingDatabase(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusRestoring) && inst.CurrentStep == domain.RestoreStepReplacing
}

// stopInterruptedRestore reports whether the project was marked stopped. A
// restore running on any replica holds the lease and is left alone.
func (s *ProvisioningService) stopInterruptedRestore(ctx context.Context, projectID string) bool {
	release, claimed, err := s.claimer().Claim(ctx, projectID, OperationRestore)
	if err != nil {
		log.Printf("recover interrupted restore of %s: claim the project: %v", projectID, err)
		return false
	}
	if !claimed {
		return false
	}
	defer release()
	// Read again under the lease: the run may have ended since the listing.
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil || !replacingDatabase(inst) {
		return false
	}
	// A row that already names a way back keeps naming it.
	reason := inst.FailureReason
	if reason == "" {
		reason = InPlaceInterruptedReason
	}
	if openingMayHaveHappened(inst) {
		reason = interruptedOpeningReason(inst)
	} else {
		reason = withLaterRows(reason)
	}
	err = s.store.RecordRestoreInterrupted(projectID, domain.RestoreStepRestoreStopped, reason)
	if err != nil && !errors.Is(err, storage.ErrProjectNotRestoring) {
		log.Printf("recover interrupted restore of %s: mark it stopped: %v", projectID, err)
	}
	return err == nil
}
