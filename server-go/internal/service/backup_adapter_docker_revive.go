package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// bringBackRemoved sets a database whose container was removed up again over its data volume (EXC-1273),
// so that it is copied before it is replaced, and replacing it frees the volume. Without it the volume would
// stay beside the new database's and block a later major upgrade.
func (a *DockerBackupAdapter) bringBackRemoved(ctx context.Context, dc provisioner.DockerClient, inst *domain.DatabaseInstance) error {
	a.mu.RLock()
	plans, ports := a.plans, a.hostPorts
	a.mu.RUnlock()
	existing, err := provisioner.ExistingDataVolumes(ctx, dc, inst.ProjectID)
	if err != nil || len(existing) == 0 {
		return err
	}
	plan, _, err := restorePlanOf(ctx, plans, inst)
	if err != nil {
		return err
	}
	engine := provisioner.NewDockerPostgreSQLProvisioner(dc)
	engine.SetHostPorts(ports)
	id, err := engine.BringBack(ctx, inst, plan.Config)
	if err != nil || id == "" {
		return err
	}
	return a.recordContainer(inst, id)
}
