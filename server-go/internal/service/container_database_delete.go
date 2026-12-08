package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrDatabaseHoldsProjectApps refuses deleting the database whose namespace is the project's own, where
// the project's apps run, while the project holds another database: its delete removes that namespace.
var ErrDatabaseHoldsProjectApps = storage.ErrDatabaseHoldsProjectApps

// ErrDatabaseHoldsApps refuses deleting a database with apps or sites filed under it while a sibling stays.
var ErrDatabaseHoldsApps = storage.ErrDatabaseHoldsApps

// ErrDatabasesChanged refuses a delete whose caller's account of the project's databases is out of date.
var ErrDatabasesChanged = storage.ErrDatabasesChanged

// refuseWhileOthersDependOn is the delete guard, whatever path the delete takes: a database replicas
// stream from, and the database that holds the project's apps namespace while siblings exist, stay.
func (s *ProvisioningService) refuseWhileOthersDependOn(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := s.refuseSourceWithReplicas(inst.ProjectID); err != nil {
		return err
	}
	return s.refuseAppsNamespaceWithSiblings(ctx, inst)
}

// refuseAppsNamespaceWithSiblings is the early answer; with a store that holds containers the store decides
// again, in the transaction that starts the deletion. The container is read and never guessed: one that
// cannot be read refuses the delete. A teardown already under way is never refused, so it cannot be
// stranded half done. A sibling that is itself scheduled or being deleted does not hold the delete.
func (s *ProvisioningService) refuseAppsNamespaceWithSiblings(ctx context.Context, inst *domain.DatabaseInstance) error {
	if domain.IsDeletionStatus(inst.Status) {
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
		return fmt.Errorf(readContainerFormat, inst.ProjectID, err)
	}
	if container.Namespace != inst.Namespace {
		return nil
	}
	staying, err := s.siblingStaying(ctx, container.ID, inst.ProjectID)
	if err != nil {
		return err
	}
	if staying != "" {
		return &storage.AppsNamespaceHeldError{ProjectID: inst.ProjectID, HeldBy: staying}
	}
	return nil
}

// DeletionOrder is the order a teardown of many databases takes (domain.DependantsFirst), knowing which
// database lives in its project's own namespace. A container that cannot be read is logged and its
// database ordered last: the delete guard still decides.
func (s *ProvisioningService) DeletionOrder(ctx context.Context, instances []*domain.DatabaseInstance) []*domain.DatabaseInstance {
	holders := make(map[string]bool, len(instances))
	for _, inst := range instances {
		holders[inst.ProjectID] = s.holdsProjectApps(ctx, inst)
	}
	return domain.DependantsFirst(instances, func(inst *domain.DatabaseInstance) bool { return holders[inst.ProjectID] })
}

func (s *ProvisioningService) holdsProjectApps(ctx context.Context, inst *domain.DatabaseInstance) bool {
	if s.containers == nil || inst.IsReadReplica() {
		return false
	}
	container, err := s.containers.ProjectForDatabase(ctx, inst.ProjectID)
	if errors.Is(err, storage.ErrContainerNotFound) {
		return false
	}
	if err != nil {
		log.Printf("deletion order: read the container of %s: %v", inst.ProjectID, err)
		return true
	}
	return container.Namespace == inst.Namespace
}

// siblingStaying is a database of the container, other than projectID, that is not scheduled for deletion
// or being deleted; "" when there is none.
func (s *ProvisioningService) siblingStaying(ctx context.Context, containerID, projectID string) (string, error) {
	services, err := s.containers.ServicesOfProject(ctx, containerID)
	if err != nil {
		return "", fmt.Errorf("list the databases of %s: %w", containerID, err)
	}
	for _, service := range services {
		if service.Kind != domain.ServiceDatabase || service.ID == projectID {
			continue
		}
		row, err := s.store.FindByProjectID(service.ID)
		if err != nil {
			return "", fmt.Errorf("read database %s: %w", service.ID, err)
		}
		if row != nil && !domain.IsDeletionStatus(row.Status) && row.Status != string(domain.StatusPendingDeletion) {
			return row.ProjectID, nil
		}
	}
	return "", nil
}

// checkExpectedLast refuses a delete whose caller said whether this is the project's last database and was
// wrong. A store that holds containers answers under the org lock; nothing said, nothing checked.
func (s *ProvisioningService) checkExpectedLast(ctx context.Context, inst *domain.DatabaseInstance, opts DeprovisionOptions) error {
	if opts.ExpectLastDatabase == nil || domain.IsDeletionStatus(inst.Status) {
		return nil
	}
	stays, err := s.siblingStays(ctx, inst)
	if err != nil {
		return err
	}
	if stays == *opts.ExpectLastDatabase {
		return fmt.Errorf(banBusyFormat, ErrDatabasesChanged, inst.ProjectID)
	}
	return nil
}

func (s *ProvisioningService) siblingStays(ctx context.Context, inst *domain.DatabaseInstance) (bool, error) {
	if checker, ok := s.store.(storage.SiblingChecker); ok {
		return checker.SiblingStays(ctx, inst.ProjectID)
	}
	if s.containers == nil {
		return false, nil
	}
	container, err := s.containers.ProjectForDatabase(ctx, inst.ProjectID)
	if errors.Is(err, storage.ErrContainerNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf(readContainerFormat, inst.ProjectID, err)
	}
	staying, err := s.siblingStaying(ctx, container.ID, inst.ProjectID)
	return staying != "", err
}
