package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrDatabaseHoldsProjectApps refuses deleting the database whose namespace is the project's own, where
// the project's apps run, while the project holds another database: its delete removes that namespace.
var ErrDatabaseHoldsProjectApps = errors.New("this database shares its namespace with the project's apps: delete the project's other databases first")

// refuseWhileOthersDependOn is the delete guard, whatever path the delete takes: a database replicas
// stream from, and the database that holds the project's apps namespace while siblings exist, stay.
func (s *ProvisioningService) refuseWhileOthersDependOn(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := s.refuseSourceWithReplicas(inst.ProjectID); err != nil {
		return err
	}
	return s.refuseAppsNamespaceWithSiblings(ctx, inst)
}

// refuseAppsNamespaceWithSiblings reads the container and never guesses: one that cannot be read refuses
// the delete. A teardown already under way is never refused, so it cannot be stranded half done. Any
// other database row of the container counts, whatever its state.
func (s *ProvisioningService) refuseAppsNamespaceWithSiblings(ctx context.Context, inst *domain.DatabaseInstance) error {
	if domain.IsDeletionStatus(inst.Status) || inst.Status == string(domain.StatusPendingDeletion) {
		return nil
	}
	if s.containers == nil {
		if _, holds := s.store.(storage.ProjectReader); holds {
			return errContainersNotWired
		}
		return nil
	}
	container, err := s.containers.ProjectForDatabase(ctx, inst.ProjectID)
	if err != nil {
		return fmt.Errorf("read the container of %s: %w", inst.ProjectID, err)
	}
	if container.Namespace != inst.Namespace {
		return nil
	}
	held, err := s.containers.DatabasesInProject(ctx, container.ID)
	if err != nil {
		return fmt.Errorf("count the databases of %s: %w", container.ID, err)
	}
	if held > 1 {
		return fmt.Errorf(parenFormat, ErrDatabaseHoldsProjectApps, inst.ProjectID)
	}
	return nil
}
