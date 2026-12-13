package service

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// HeldDatabaseBuilt is told when the database a held backup restore added has been built: ok is true for a database
// that is RESTORING and ready to be loaded, false for a build that failed (already cleared away, with its reason on the container).
type HeldDatabaseBuilt func(ctx context.Context, databaseID string, ok bool)

// AddRestoringDatabase admits an add of a database exactly as AddContainerDatabase does, so the org's suspension, its
// credit, its plan and the container's own limits all apply (EXC-944), and answers 202-style once it is PROVISIONING.
// The build then runs on and leaves the database RESTORING, never ACTIVE: no caller may use it before its data is
// loaded. built is told when the build ends; the caller activates the database or removes it.
func (s *ProvisioningService) AddRestoringDatabase(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest, built HeldDatabaseBuilt) (*domain.ProvisioningResponse, error) {
	ctx = context.WithoutCancel(ctx)
	req.ProjectName = s.nameForRestoredDatabase(ctx, containerID, req.ProjectName)
	add, err := s.admitContainerDatabase(ctx, containerID, ownerID, req)
	if err != nil {
		return nil, err
	}
	add.admitted.opts.Unverified = true
	accepted := projectResponse(add.admitted.inst)
	s.startInBackground(func() {
		resp, err := add.run(ctx)
		built(ctx, accepted.ProjectID, err == nil && resp != nil && resp.Status == string(domain.StatusRestoring))
	})
	return accepted, nil
}

// SettleRestoredDatabase activates a database a held restore loaded, only if it is still RESTORING (a delete that
// claimed it meanwhile owns it).
func (s *ProvisioningService) SettleRestoredDatabase(databaseID string) error {
	inst, err := s.store.FindByProjectID(databaseID)
	if err != nil {
		return err
	}
	if inst == nil || inst.Status != string(domain.StatusRestoring) {
		return storage.ErrProjectNotRestoring
	}
	markProjectActive(inst)
	if err := s.store.Update(inst); errors.Is(err, storage.ErrProjectDeleting) {
		return storage.ErrProjectNotRestoring
	} else if err != nil {
		return err
	}
	return nil
}

// RemoveFailedRestoredDatabase removes a database a held restore created and could not load, its backups with it
// (an empty copy must not be held), and records why on its container so the caller is told.
func (s *ProvisioningService) RemoveFailedRestoredDatabase(ctx context.Context, containerID, databaseID, reason string) error {
	s.recordContainerAddFailure(ctx, containerID, reason)
	return s.DeprovisionWithOptions(ctx, databaseID, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)})
}

// nameForRestoredDatabase drops the name when the database fills the container's database-less stub, which keeps the
// project's own name; every other add is named as the caller asked.
func (s *ProvisioningService) nameForRestoredDatabase(ctx context.Context, containerID, name string) string {
	if s.containers == nil {
		return name
	}
	if stub, _, err := s.databasesOf(ctx, containerID); err == nil && stub != "" {
		return ""
	}
	return name
}
