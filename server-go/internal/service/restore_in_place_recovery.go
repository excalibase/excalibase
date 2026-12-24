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
// the customer restore again. It never turns one ACTIVE: whether the database
// holds what was asked for, with its passwords and replication back, was known
// only to the run that is gone.
func (s *ProvisioningService) RecoverInterruptedInPlaceRestores(ctx context.Context) []string {
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list projects to recover interrupted in-place restores: %v", err)
		return nil
	}
	var recovered []string
	for _, inst := range all {
		// Whatever its status: a deletion can be cancelled and a pause ends.
		if leftStopped(inst) {
			s.resumeAbandonedWrites(ctx, inst.ProjectID)
		}
		if replacingDatabase(inst) && s.stopInterruptedRestore(ctx, inst.ProjectID) {
			recovered = append(recovered, inst.ProjectID)
		}
	}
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
	err = s.store.RecordRestoreInterrupted(projectID, domain.RestoreStepRestoreStopped, reason)
	if err != nil && !errors.Is(err, storage.ErrProjectNotRestoring) {
		log.Printf("recover interrupted restore of %s: mark it stopped: %v", projectID, err)
	}
	return err == nil
}
