package service

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ErrContainerStoreMissing is an action on a project container where the service holds no container store
// (the file store has none).
var ErrContainerStoreMissing = errors.New("project containers are not available")

// FindContainer reads one project container, ErrContainerNotFound when it is not there.
func (s *ProvisioningService) FindContainer(ctx context.Context, id string) (*domain.Project, error) {
	if s.containers == nil {
		return nil, ErrContainerStoreMissing
	}
	return s.containers.FindProject(ctx, id)
}

// RemoveEmptyContainer removes a project container that holds no database, app or site, through the one
// removal a customer's delete of an empty project uses (EXC-1085). The service backups follow the choice.
// A container that still holds something answers storage.ErrContainerNotEmpty.
func (s *ProvisioningService) RemoveEmptyContainer(ctx context.Context, id string, choice storage.BackupChoice) error {
	if s.containers == nil {
		return ErrContainerStoreMissing
	}
	return s.containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.DeleteEmptyProject(ctx, id, choice)
	})
}

// ContainerHoldCount counts what keeps a container from being removed: its databases, apps and sites.
func (s *ProvisioningService) ContainerHoldCount(ctx context.Context, id string) (int, error) {
	if s.containers == nil {
		return 0, ErrContainerStoreMissing
	}
	services, err := s.containers.ServicesOfProject(ctx, id)
	return len(services), err
}

// sweepDueContainers removes the native containers whose grace has ended and that no database row carries:
// the database sweep never sees them. One that an app or site still holds waits, as a database waits for
// what depends on it. The backups of a removed container are kept, the choice of a delete nobody stated.
func (s *ProvisioningService) sweepDueContainers(ctx context.Context, now time.Time, report *DeletionSweepReport) {
	due, ok := s.containers.(storage.DueContainerStore)
	if !ok {
		return
	}
	ids, err := due.DueNativeContainers(ctx, now)
	if err != nil {
		log.Printf("deletion sweep: list due containers: %v", err)
		return
	}
	for _, id := range ids {
		gone, err := due.RemoveDueContainer(ctx, id, now, storage.KeepBackups)
		switch {
		case err == nil && gone:
			report.Deleted = append(report.Deleted, id)
		case err == nil:
			// Restored, rescheduled or already gone since the list was read.
		case errors.Is(err, storage.ErrContainerNotEmpty):
			log.Printf("deletion sweep: project %s waits for the apps or sites it holds", id)
		default:
			log.Printf("deletion sweep: project %s: %v", id, err)
			report.Failed = append(report.Failed, id)
		}
	}
}
