package provisioner

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
)

// scriptInto feeds a script to cmd in the container, for dbscript.
func (p *DockerPostgreSQLProvisioner) scriptInto(containerID string, cmd []string) dbscript.Run {
	return func(ctx context.Context, script string) (string, error) {
		return p.docker.ExecInContainerStdin(ctx, containerID, cmd, script)
	}
}
