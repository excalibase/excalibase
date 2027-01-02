package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// StartForBackup starts a database that is stopped, so a held backup can dump it (EXC-944). A project scheduled for
// deletion is stopped at once and removed when its grace ends, so by then its database is down: on a single host
// the container is stopped, on Kubernetes the CNPG cluster is hibernated. A database that runs is left as it is.
//
// It starts the workload only, through the pauser. It records no status, restarts no replication and publishes no
// endpoint: the project stays PENDING_DELETION and the removal that asked for the dump takes the workload down next.
func (s *PauseService) StartForBackup(ctx context.Context, inst *domain.DatabaseInstance) error {
	pauser, ok := s.pauserFor(inst)
	if !ok {
		return nil
	}
	stopped, err := pauser.WorkloadStopped(ctx, inst.Namespace, inst.Infra.ClusterName)
	if err != nil {
		return fmt.Errorf("read whether the database of %s runs: %w", inst.ProjectID, err)
	}
	if !stopped {
		return nil
	}
	return pauser.Resume(ctx, inst.Namespace, inst.Infra.ClusterName)
}
