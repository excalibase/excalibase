package provisioner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1273: a paused database is a stopped container, which anything on the host may remove. A database
// with a data volume is set up again over it before a resume.

// broughtBackReadyTimeout is for a database that may recover before it takes connections, after its
// container was removed while it ran.
const broughtBackReadyTimeout = 5 * time.Minute

const postgresPasswordEnv = "POSTGRES_PASSWORD"

var errTwoDataVolumes = errors.New("the database's container is gone and the project has two data volumes; " +
	"the server's operator has to remove the one that is not current")

// BringBack creates and starts the project's database over its data volume when its container was removed.
// It answers the new container's id, or "" when there was nothing to bring back: the recorded container is
// there, or the database keeps its data in no named volume.
func (p *DockerPostgreSQLProvisioner) BringBack(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (string, error) {
	status, err := p.docker.ContainerStatus(ctx, inst.Namespace)
	if err != nil || status != containerNotFound {
		return "", err
	}
	volumes, err := ExistingDataVolumes(ctx, p.docker, inst.ProjectID)
	if err != nil || len(volumes) == 0 {
		return "", err
	}
	status, err = p.docker.ContainerStatus(ctx, DatabaseContainerName(inst.ProjectID))
	if err != nil {
		return "", err
	}
	if status != containerNotFound {
		return p.adopt(ctx, inst, plan)
	}
	if len(volumes) > 1 {
		return "", fmt.Errorf("%w: %s", errTwoDataVolumes, strings.Join(volumes, ", "))
	}
	id, err := p.createOverVolume(ctx, inst, plan, volumes[0])
	if err != nil {
		return "", err
	}
	if err := p.startBroughtBack(ctx, inst, plan, id); err != nil {
		// The next resume starts over; the data volume stays.
		data := p.docker.(DataVolumes)
		return "", errors.Join(err, data.RemoveContainerKeepingData(context.WithoutCancel(ctx), id))
	}
	return id, nil
}

// adopt finishes the container an earlier bring-back made and did not record. It is never removed: what
// stands under the project's name may hold its data in a volume of its own.
func (p *DockerPostgreSQLProvisioner) adopt(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (string, error) {
	state, err := p.docker.ContainerState(ctx, DatabaseContainerName(inst.ProjectID))
	if err != nil {
		return "", err
	}
	if err := p.startBroughtBack(ctx, inst, plan, state.ID); err != nil {
		return "", err
	}
	return state.ID, nil
}

func (p *DockerPostgreSQLProvisioner) createOverVolume(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig, volume string) (string, error) {
	spec, err := p.broughtBackSpec(ctx, inst, plan)
	if err != nil {
		return "", err
	}
	spec.DataVolumeName = volume
	id, err := p.docker.CreateContainerSpec(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("set the removed container up again: %w", err)
	}
	return id, nil
}

// broughtBackSpec is the database's container as it was made. The data directory keeps its users and
// passwords; the superuser password here only feeds the image's entrypoint.
func (p *DockerPostgreSQLProvisioner) broughtBackSpec(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig) (ContainerSpec, error) {
	limits, err := LimitsForTier(plan)
	if err != nil {
		return ContainerSpec{}, err
	}
	if inst.DocumentDB {
		ports, err := p.DocumentDBPorts(ctx, inst.ProjectID)
		if err != nil {
			return ContainerSpec{}, err
		}
		database, _ := DocumentDBLimits(limits)
		return DocumentDBDatabaseSpec(inst.ProjectID, inst.PostgresVersion, inst.DatabaseName, generatePassword(), inst.Username, database, ports)
	}
	image, err := config.DockerPostgresImage(inst.PostgresVersion)
	if err != nil {
		return ContainerSpec{}, err
	}
	port, err := p.HostPort(ctx, inst.ProjectID)
	if err != nil {
		return ContainerSpec{}, fmt.Errorf("hold the project's host port: %w", err)
	}
	return ContainerSpec{
		Name: DatabaseContainerName(inst.ProjectID), Image: image,
		// The data directory exists, so the image's entrypoint creates nothing from these.
		Env:   map[string]string{postgresPasswordEnv: generatePassword()},
		Ports: map[string]string{"5432": port}, Limits: limits,
		Cmd: PostgresCommand(plan), Project: inst.ProjectID, DataVolume: PostgresDataMount,
	}, nil
}

// startBroughtBack gives the new container the WAL archive directory the data directory's archive_command
// writes to, which was the removed container's own, then starts it and a DocumentDB project's gateway.
func (p *DockerPostgreSQLProvisioner) startBroughtBack(ctx context.Context, inst *domain.DatabaseInstance, plan config.TierConfig, id string) error {
	owner := PostgresImageOwner
	if inst.DocumentDB {
		owner = DocumentDBImageOwner
	}
	archive, err := WALArchiveDirTar(owner)
	if err != nil {
		return err
	}
	if err := p.docker.CopyToContainer(ctx, id, "/", bytes.NewReader(archive)); err != nil {
		return fmt.Errorf("create the WAL archive: %w", err)
	}
	if err := p.StartHoldingPort(ctx, id); err != nil {
		return fmt.Errorf("start the container set up again: %w", err)
	}
	if err := p.docker.WaitForHealthy(ctx, id); err != nil {
		return fmt.Errorf("wait healthy: %w", err)
	}
	recovering := *p
	recovering.startPoller.Timeout = broughtBackReadyTimeout
	if err := recovering.awaitAccepting(ctx, id); err != nil {
		return err
	}
	if !inst.DocumentDB {
		return nil
	}
	return p.replaceGateway(ctx, inst.ProjectID, plan, id)
}

// replaceGateway gives the new database container a gateway: one left from the removed container shares
// that container's network, which is gone. Its certificate is kept when it can still be read.
func (p *DockerPostgreSQLProvisioner) replaceGateway(ctx context.Context, projectID string, plan config.TierConfig, database string) error {
	limits, err := LimitsForTier(plan)
	if err != nil {
		return err
	}
	_, share := DocumentDBLimits(limits)
	kept, found, err := ReadDocumentDBGatewayTLS(ctx, p.docker, projectID)
	if err != nil {
		return fmt.Errorf("read the DocumentDB gateway's certificate: %w", err)
	}
	if err := p.docker.RemoveContainer(ctx, DocumentDBGatewayName(projectID)); err != nil {
		return err
	}
	if found {
		return StartDocumentDBGatewayWithTLS(ctx, p.docker, projectID, database, share, kept)
	}
	return StartDocumentDBGateway(ctx, p.docker, projectID, database, share)
}
