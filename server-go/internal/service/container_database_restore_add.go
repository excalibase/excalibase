package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrHeldRestoreIntoStub is a restore into a project that has no database yet: create the database first, then restore into the project.
var ErrHeldRestoreIntoStub = errors.New("this project has no database yet; add a database to the project first, then restore the backup into it")

// HeldDatabaseBuilt is told when the database a held backup restore added has been built: ok is true for a database
// that is RESTORING and ready to be loaded, false for a build that failed (already cleared away, with its reason on the container).
// An ok database comes with the lease of its load, held until release is called: while it is held no recovery pass
// removes the database, and once the process dies it is free and the pass does (RecoverInterruptedHeldRestores).
type HeldDatabaseBuilt func(ctx context.Context, databaseID string, ok bool, release func())

// HeldRestoreInterruptedReason is why a restore the process did not live to finish was removed.
const HeldRestoreInterruptedReason = "the restore was interrupted before the backup was loaded, so the new database was removed and nothing else was changed"

// AddRestoringDatabase admits an add of a database exactly as AddContainerDatabase does, so the org's suspension, its
// credit, its plan and the container's own limits all apply (EXC-944), and answers 202-style once it is PROVISIONING.
// The build then runs on and leaves the database RESTORING, never ACTIVE: no caller may use it before its data is
// loaded. built is told when the build ends; the caller activates the database or removes it.
func (s *ProvisioningService) AddRestoringDatabase(ctx context.Context, containerID, ownerID string, req domain.ProvisioningRequest, built HeldDatabaseBuilt) (*domain.ProvisioningResponse, error) {
	ctx = context.WithoutCancel(ctx)
	if err := s.refuseStub(ctx, containerID); err != nil {
		return nil, err
	}
	add, err := s.admitContainerDatabase(ctx, containerID, ownerID, req)
	if err != nil {
		return nil, err
	}
	add.admitted.opts.Unverified = true
	accepted := projectResponse(add.admitted.inst)
	s.startInBackground(func() {
		resp, err := add.run(ctx)
		if err != nil || resp == nil || resp.Status != string(domain.StatusRestoring) {
			built(ctx, accepted.ProjectID, false, func() {})
			return
		}
		release, err := s.holdHeldLoad(ctx, accepted.ProjectID)
		if err != nil {
			log.Printf("held restore into %s: take the load's lease: %v", accepted.ProjectID, err)
			s.removeUnloadedDatabase(ctx, containerID, accepted.ProjectID, HeldRestoreInterruptedReason)
			built(ctx, accepted.ProjectID, false, func() {})
			return
		}
		built(ctx, accepted.ProjectID, true, release)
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

// refuseStub refuses a restore into a project whose only database is the database-less stub. An add fills the stub
// under its own id, so a failed load would have to remove the project's own row, and its backups with it: a restore
// removes only what it created, so it never starts there (EXC-944).
func (s *ProvisioningService) refuseStub(ctx context.Context, containerID string) error {
	if s.containers == nil {
		return nil
	}
	stub, _, err := s.databasesOf(ctx, containerID)
	if err != nil {
		return err
	}
	if stub != "" {
		return ErrHeldRestoreIntoStub
	}
	return nil
}

// removeUnloadedDatabase removes a database a held restore created, logging a removal that did not work.
func (s *ProvisioningService) removeUnloadedDatabase(ctx context.Context, containerID, databaseID, reason string) {
	if err := s.RemoveFailedRestoredDatabase(ctx, containerID, databaseID, reason); err != nil {
		log.Printf("ERROR: remove the database %s of a held backup restore: %v", databaseID, err)
	}
}

// holdHeldLoad takes the lease of a held restore's load and files the database as being loaded, so a recovery pass
// can tell a load that is alive (lease held) from one the process did not survive (lease free).
func (s *ProvisioningService) holdHeldLoad(ctx context.Context, databaseID string) (func(), error) {
	inst, release, err := s.holdProject(ctx, databaseID, OperationAddDatabase, requireRestoring)
	if err != nil {
		return nil, err
	}
	inst.CurrentStep = domain.RestoreStepLoadingHeldBackup
	if err := s.store.UpdateIfStatus(inst, string(domain.StatusRestoring)); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// requireRestoring admits only a database that is RESTORING.
func requireRestoring(projectID, status string) error {
	if status != string(domain.StatusRestoring) {
		return fmt.Errorf("project %s is %s: %w", projectID, status, storage.ErrProjectNotRestoring)
	}
	return nil
}

// RecoverInterruptedHeldRestores removes the databases a held backup restore was loading when its process died: a
// RESTORING database filed as being loaded whose lease nobody holds. Only the database the restore created goes,
// with its backups (an empty copy must not be held), and the reason is left on its project. A load alive on another
// replica holds its lease and is left alone.
func (s *ProvisioningService) RecoverInterruptedHeldRestores(ctx context.Context) []string {
	if s.containers == nil {
		return nil
	}
	all, err := s.store.FindAll()
	if err != nil {
		log.Printf("ERROR: list databases to recover interrupted held restores: %v", err)
		return nil
	}
	var recovered []string
	for _, inst := range all {
		if inst.Status != string(domain.StatusRestoring) || inst.CurrentStep != domain.RestoreStepLoadingHeldBackup {
			continue
		}
		if s.recoverHeldRestore(ctx, inst.ProjectID) {
			recovered = append(recovered, inst.ProjectID)
		}
	}
	return recovered
}

func (s *ProvisioningService) recoverHeldRestore(ctx context.Context, databaseID string) bool {
	container, err := s.containers.ProjectForDatabase(ctx, databaseID)
	if err != nil || container == nil {
		return false
	}
	inst, release, err := s.holdProject(ctx, databaseID, OperationAddDatabase, requireRestoring)
	if err != nil {
		if !errors.Is(err, ErrProjectOperationRunning) {
			log.Printf("recover interrupted held restore into %s: %v", databaseID, err)
		}
		return false
	}
	release()
	if inst.CurrentStep != domain.RestoreStepLoadingHeldBackup {
		return false
	}
	s.removeUnloadedDatabase(ctx, container.ID, databaseID, HeldRestoreInterruptedReason)
	left, err := s.store.FindByProjectID(databaseID)
	return err == nil && left == nil
}
