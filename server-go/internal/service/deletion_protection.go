package service

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// OperationDeletionProtection turns the protection on, or switches it for a project whose restore stopped.
const OperationDeletionProtection ProjectOperation = "deletion protection change"

// protectionLeaseLimit bounds taking the lease for that switch.
const protectionLeaseLimit = 10 * time.Second

// SetDeletionProtection switches whether the project may be deleted. A project
// being restored takes it only once the restore has stopped, so that its owner
// can get rid of it (EXC-1278). Either the protection is on and nothing is deleted, or the deletion has begun
// and this is refused (EXC-1571).
func (s *ProvisioningService) SetDeletionProtection(projectID string, enabled bool) error {
	return s.setDeletionProtection(projectID, enabled, OperationDeletionProtection)
}

// UnprotectToDelete takes the protection off for staff who delete the project next. It is the first step of that delete, so
// it gets past an open job as the delete does.
func (s *ProvisioningService) UnprotectToDelete(projectID string) error {
	return s.setDeletionProtection(projectID, false, OperationDeletion)
}

func (s *ProvisioningService) setDeletionProtection(projectID string, enabled bool, op ProjectOperation) error {
	inst, err := s.GetInstance(projectID)
	if err != nil {
		return err
	}
	switch inst.Status {
	case string(domain.StatusPendingDeletion):
		return fmt.Errorf(namedFormat, ErrScheduledForDeletion, projectID)
	case string(domain.StatusRestoring):
		return s.protectStoppedRestore(projectID, enabled, op)
	}
	return s.switchProtection(inst, enabled, op)
}

// switchProtection writes under the project's lease: a pause or a delete that began before would write the row it
// read over the protection.
func (s *ProvisioningService) switchProtection(seen *domain.DatabaseInstance, enabled bool, op ProjectOperation) error {
	if err := refuseProtecting(seen); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(watchLease(context.Background()), protectionLeaseLimit)
	defer cancel()
	inst, release, err := s.holdProject(ctx, seen.ProjectID, op, anyStatus)
	if err != nil {
		return err
	}
	defer release()
	if err := refuseProtecting(inst); err != nil {
		return err
	}
	return whileHeld(ctx, func() error { return s.writeDeletionProtection(inst, enabled) })
}

// refuseProtecting names a deletion that has begun, or a restore that began since.
func refuseProtecting(inst *domain.DatabaseInstance) error {
	switch {
	case domain.IsDeletionStatus(inst.Status):
		return fmt.Errorf(namedFormat, storage.ErrProjectDeleting, inst.ProjectID)
	case inst.Status == string(domain.StatusPendingDeletion):
		return fmt.Errorf(namedFormat, ErrScheduledForDeletion, inst.ProjectID)
	case inst.Status == string(domain.StatusRestoring):
		return fmt.Errorf("%w: project is being restored", storage.ErrProjectStatusChanged)
	case deletionRecorded(inst):
		return fmt.Errorf(namedFormat, ErrScheduledForDeletion, inst.ProjectID)
	}
	return nil
}

// protectStoppedRestore writes under the project's lease, which a restore of the
// same database holds while it runs: the row is read again under it, so one that
// started meanwhile is neither refused its lease nor written over.
func (s *ProvisioningService) protectStoppedRestore(projectID string, enabled bool, op ProjectOperation) error {
	ctx, cancel := context.WithTimeout(context.Background(), protectionLeaseLimit)
	defer cancel()
	inst, release, err := s.holdProject(ctx, projectID, op, admitRestoring)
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
	if narrow, ok := s.store.(storage.DeletionProtectionWriter); ok {
		return narrow.WriteDeletionProtection(inst.ProjectID, enabled, inst.Status)
	}
	inst.DeletionProtection = &enabled
	// Pinned to the status read, so a DELETE that scheduled the project in
	// between is not written back over.
	return s.store.UpdateIfStatus(inst, inst.Status)
}
