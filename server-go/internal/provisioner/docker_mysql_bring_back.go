package provisioner

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// BringBack sets the project's database up again over its data volume when its container was removed
// (EXC-1288), and answers the container, or "" when the recorded one is there. The data directory keeps the
// users, the certificate and the binary logs, so nothing but the container was lost.
func (p *DockerMySQLProvisioner) BringBack(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (string, error) {
	status, err := p.docker.ContainerStatus(ctx, inst.Namespace)
	if err != nil || status != containerNotFound {
		return "", err
	}
	volumes, err := p.volumes()
	if err != nil {
		return "", err
	}
	if _, err := volumes.VolumeLabels(ctx, MySQLVolumeName(inst.ProjectID)); errors.Is(err, ErrVolumeNotFound) {
		return "", domain.ErrDatabaseDataGone
	} else if err != nil {
		return "", fmt.Errorf("read the data volume: %w", err)
	}
	image, err := config.MySQLImage(inst.MySQLVersion)
	if err != nil {
		return "", err
	}
	container, err := p.StartOnVolume(ctx, inst.ProjectID, image, plan)
	if err != nil {
		// The next resume starts over; the data volume stays.
		if container != "" {
			err = errors.Join(err, p.RemoveContainer(context.WithoutCancel(ctx), container))
		}
		return "", err
	}
	return container, nil
}
