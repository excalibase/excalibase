package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
	if err != nil {
		return newRemovedDatabaseError(inst.ProjectID, existing, err)
	}
	if id == "" {
		return nil
	}
	return a.recordContainer(inst, id)
}

// removedDatabaseError is a removed database that could not be started again from its data.
type removedDatabaseError struct {
	volumes []string
	cause   error
}

// newRemovedDatabaseError names the volumes with the project's id left out: the text scrubber takes a name
// holding one for an internal namespace, and the reader knows which project it is.
func newRemovedDatabaseError(projectID string, volumes []string, cause error) *removedDatabaseError {
	named := make([]string, len(volumes))
	for i, volume := range volumes {
		named[i] = strings.Replace(volume, projectID, "<project id>", 1)
	}
	return &removedDatabaseError{volumes: named, cause: cause}
}

func (e *removedDatabaseError) Error() string { return e.cause.Error() }

func (e *removedDatabaseError) Unwrap() error { return e.cause }

const removedRefusalFormat = "The restore did not start. Nothing was changed: the database's container had been removed and the " +
	"database could not be started again from its data. You can restore into a new project instead. " +
	"The data is still on the server, in the volume %s."

// refusalWords is what a refused in-place restore says: the way out for a removed database, else otherwise.
func refusalWords(err error, otherwise string) string {
	var removed *removedDatabaseError
	if !errors.As(err, &removed) {
		return otherwise
	}
	return fmt.Sprintf(removedRefusalFormat, strings.Join(removed.volumes, " and "))
}
