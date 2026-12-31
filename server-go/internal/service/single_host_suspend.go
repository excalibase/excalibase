package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A single host binds a project's database port when it creates the container,
// so there is no Service to withdraw as on Kubernetes: a suspension stops the
// container, which closes the port, and an unsuspend starts it again (EXC-845).
// SingleHostEndpointService is the PublicEndpointReconciler the suspension step
// drives on a single host.

// Withdraw stops the project's database container, and with it the DocumentDB
// gateway that shares its network namespace.
func (s *SingleHostEndpointService) Withdraw(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !s.servesOnThisHost(inst) {
		return nil
	}
	if inst.DocumentDB {
		if err := s.stopIfRunning(ctx, provisioner.DocumentDBGatewayName(inst.ProjectID)); err != nil {
			return err
		}
	}
	return s.stopIfRunning(ctx, inst.Namespace)
}

// Publish starts the database again. A gateway holds the namespace of the
// database container it started beside, so a stale one is restarted in the new
// one; a gateway that serves is left alone.
func (s *SingleHostEndpointService) Publish(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !s.servesOnThisHost(inst) {
		return nil
	}
	database, err := s.docker.ContainerState(ctx, inst.Namespace)
	if err != nil {
		return fmt.Errorf("read the database container of %s: %w", inst.ProjectID, err)
	}
	if !database.Found {
		return nil
	}
	if !database.Running {
		if err := s.docker.StartContainer(ctx, inst.Namespace); err != nil {
			return fmt.Errorf("start the database container of %s: %w", inst.ProjectID, err)
		}
		if err := s.docker.WaitForHealthy(ctx, inst.Namespace); err != nil {
			return fmt.Errorf("wait for the database of %s: %w", inst.ProjectID, err)
		}
	}
	if !inst.DocumentDB {
		return nil
	}
	gateway, err := s.docker.ContainerState(ctx, provisioner.DocumentDBGatewayName(inst.ProjectID))
	if err != nil || !gateway.Found {
		return err
	}
	// database is as read before the start above: one just started has a new namespace.
	if database.Running {
		stale, err := provisioner.DocumentDBGatewayStale(ctx, s.docker, inst.ProjectID, inst.Namespace)
		if err != nil || !stale {
			return err
		}
	}
	return provisioner.RestartDocumentDBGateway(ctx, s.docker, inst.ProjectID)
}

// Release has nothing to free: the host port goes with the container's own teardown.
func (s *SingleHostEndpointService) Release(context.Context, *domain.DatabaseInstance) error {
	return nil
}

func (s *SingleHostEndpointService) servesOnThisHost(inst *domain.DatabaseInstance) bool {
	return inst != nil && inst.DeploymentMode == domain.ModeDocker
}

func (s *SingleHostEndpointService) stopIfRunning(ctx context.Context, container string) error {
	state, err := s.docker.ContainerState(ctx, container)
	if err != nil {
		return fmt.Errorf("read container %s: %w", container, err)
	}
	if !state.Found || !state.Running {
		return nil
	}
	if err := s.docker.StopContainer(ctx, container); err != nil {
		return errors.Join(fmt.Errorf("stop container %s", container), err)
	}
	return nil
}
