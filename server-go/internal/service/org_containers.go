package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// RemoveOrgContainers deletes the project containers of an org once their databases are gone, by the
// delete a normal project delete takes: the container is removed only while it is empty, and its service
// backups are kept for the retention period, never dropped with the row (KeepBackups). It answers the ids
// it could not remove. A container that still holds a database named in covered is not reported again:
// the caller already knows that database failed. A container another run removed first counts as done.
func (s *ProvisioningService) RemoveOrgContainers(ctx context.Context, orgID string, covered map[string]bool) ([]string, error) {
	if s.containers == nil {
		return nil, nil
	}
	held, err := s.containers.ProjectsOfOrg(ctx, orgID)
	if err != nil {
		return nil, fmt.Errorf("list the project containers of %s: %w", orgID, err)
	}
	var failed []string
	for _, container := range held {
		if err := s.removeOrgContainer(ctx, container.ID); err != nil {
			if s.coveredByFailedService(ctx, container.ID, err, covered) {
				continue
			}
			log.Printf("action=remove_org_container org=%s container=%s status=failed err=%v", orgID, container.ID, err)
			failed = append(failed, container.ID)
		}
	}
	return failed, nil
}

func (s *ProvisioningService) removeOrgContainer(ctx context.Context, containerID string) error {
	err := s.containers.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.DeleteEmptyProject(ctx, containerID, storage.KeepBackups)
	})
	if errors.Is(err, storage.ErrContainerNotFound) {
		return nil
	}
	return err
}

func (s *ProvisioningService) coveredByFailedService(ctx context.Context, containerID string, cause error, covered map[string]bool) bool {
	if !errors.Is(cause, storage.ErrContainerNotEmpty) || len(covered) == 0 {
		return false
	}
	services, err := s.containers.ServicesOfProject(ctx, containerID)
	if err != nil {
		return false
	}
	for _, service := range services {
		if service.Kind == domain.ServiceDatabase && covered[service.ID] {
			return true
		}
	}
	return false
}
