package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// OperationDeletionProtection switches the protection of a project whose restore stopped.
const OperationDeletionProtection ProjectOperation = "deletion protection change"

// protectionLeaseLimit bounds taking the lease for that switch.
const protectionLeaseLimit = 10 * time.Second

// SetDeletionProtection switches whether the project may be deleted. A project
// being restored takes it only once the restore has stopped, so that its owner
// can get rid of it (EXC-1278).
func (s *ProvisioningService) SetDeletionProtection(projectID string, enabled bool) error {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return err
	}
	switch inst.Status {
	case string(domain.StatusPendingDeletion):
		return fmt.Errorf(namedFormat, ErrScheduledForDeletion, projectID)
	case string(domain.StatusRestoring):
		return s.protectStoppedRestore(projectID, enabled)
	}
	return s.writeDeletionProtection(inst, enabled)
}

// protectStoppedRestore writes under the project's lease, which a restore of the
// same database holds while it runs: the row is read again under it, so one that
// started meanwhile is neither refused its lease nor written over.
func (s *ProvisioningService) protectStoppedRestore(projectID string, enabled bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), protectionLeaseLimit)
	defer cancel()
	inst, release, err := s.holdProject(ctx, projectID, OperationDeletionProtection, admitRestoring)
	if err != nil {
		return err
	}
	defer release()
	if inst.CurrentStep != domain.RestoreStepRestoreStopped {
		return fmt.Errorf("%w: project is being restored", storage.ErrProjectStatusChanged)
	}
	return s.writeDeletionProtection(inst, enabled)
}

func admitRestoring(projectID, status string) error {
	if status != string(domain.StatusRestoring) {
		return fmt.Errorf(namedFormat, storage.ErrProjectStatusChanged, projectID)
	}
	return nil
}

func (s *ProvisioningService) writeDeletionProtection(inst *domain.DatabaseInstance, enabled bool) error {
	inst.DeletionProtection = &enabled
	// Pinned to the status read, so a DELETE that scheduled the project in
	// between is not written back over.
	return s.store.UpdateIfStatus(inst, inst.Status)
}
