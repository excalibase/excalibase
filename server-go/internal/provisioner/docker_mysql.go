package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// DockerMySQLProvisioner runs MySQL projects as one container each on a
// single host (EXC-592): one instance, HA stays on Kubernetes (ADR 0038).
// Every lifecycle step waits on a real query over the socket, never on the
// container's state alone.
type DockerMySQLProvisioner struct {
	docker DockerClient
	// readyPoller bounds a wait for a held host port; stopPoller a wait for
	// the container to stop or go.
	readyPoller Poller
	stopPoller  Poller
	// watch bounds a wait for mysqld to answer (EXC-1288).
	watch StartWatch
	// hostPorts holds each project's host port; nil lets the engine pick one
	// on every start.
	hostPorts HostPortAllocator
}

// HostPortAllocator holds one host port per project until it is deleted.
type HostPortAllocator interface {
	Allocate(ctx context.Context, projectID string) (int, error)
	// AllocateMongo is a DocumentDB project's second port, for its gateway.
	AllocateMongo(ctx context.Context, projectID string) (int, error)
	// Release gives back every port the project holds.
	Release(ctx context.Context, projectID string) error
}

// VolumeClient holds named volumes, which outlive the containers using them.
type VolumeClient interface {
	// CreateVolume labels the volume as projectID's.
	CreateVolume(ctx context.Context, name, projectID string) error
	RemoveVolume(ctx context.Context, name string) error
	// VolumeLabels wraps ErrVolumeNotFound when the volume does not exist.
	VolumeLabels(ctx context.Context, name string) (map[string]string, error)
	// EnsureImage pulls an image the engine does not hold.
	EnsureImage(ctx context.Context, image string) error
}

func (p *DockerMySQLProvisioner) volumes() (VolumeClient, error) {
	volumes, ok := p.docker.(VolumeClient)
	if !ok {
		return nil, errors.New("the engine client cannot hold a data volume")
	}
	return volumes, nil
}

// SetHostPorts publishes every container on its project's own host port.
func (p *DockerMySQLProvisioner) SetHostPorts(ports HostPortAllocator) { p.hostPorts = ports }

// heldPortLimit is how long a start waits for the host port its predecessor has just freed.
const heldPortLimit = 3 * time.Minute

func NewDockerMySQLProvisioner(docker DockerClient) *DockerMySQLProvisioner {
	return &DockerMySQLProvisioner{
		docker:      docker,
		readyPoller: NewPoller(time.Second, heldPortLimit),
		watch:       newStartWatch(),
		stopPoller:  NewPoller(defaultDeletionPoll, defaultDeletionTimeout),
	}
}

// SetPollers overrides how long the provisioner waits for mysqld to answer
// and for the container to stop or go.
func (p *DockerMySQLProvisioner) SetPollers(ready, stop Poller) {
	p.readyPoller, p.stopPoller = ready, stop
	p.watch.Poller = ready
}

func (p *DockerMySQLProvisioner) SupportedType() domain.DatabaseType { return domain.MySQL }

// Provision creates and starts the container, waits for a query and creates
// the project's database. The platform users are created at registration.
func (p *DockerMySQLProvisioner) Provision(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, cb StageCallback) (*ProvisioningResult, error) {
	cb(domain.StageValidating)
	// A single host's backups are the platform's, not MOCO's to validate.
	shape := req
	shape.Backup = nil
	database, image, err := validateMySQLRequest(shape)
	if err != nil {
		return nil, err
	}
	cb(domain.StageContainerCreation)
	container, err := p.StartOnVolume(ctx, req.ProjectName, image, tier)
	if err != nil {
		return nil, err
	}
	cb(domain.StageWaitingForReady)
	cb(domain.StageCredentialGeneration)
	if _, err := p.run(ctx, container, "CREATE DATABASE IF NOT EXISTS "+mysqlIdent(database)+";"); err != nil {
		return nil, fmt.Errorf("create database %s: %w", database, err)
	}
	cb(domain.StageCompleted)
	return &ProvisioningResult{
		Host:         container,
		Port:         mysqlPort,
		DatabaseName: database,
		Username:     MySQLUserAdmin,
		SSLMode:      domain.MySQLSSLMode,
		Namespace:    container,
	}, nil
}

// PrepareImages fetches the image the build will start. A request that names no
// listed version is left for Provision to refuse.
func (p *DockerMySQLProvisioner) PrepareImages(ctx context.Context, req domain.ProvisioningRequest) error {
	fetcher, ok := p.docker.(imageFetcher)
	if !ok {
		return nil
	}
	shape := req
	shape.Backup = nil
	_, image, err := validateMySQLRequest(shape)
	if err != nil {
		return nil
	}
	return fetcher.EnsureImage(ctx, image)
}

// StartOnVolume creates and starts the project's container on image over its
// data volume (initialised when empty) and returns once mysqld answers. A container that was created is named even on failure,
// so the caller can remove it.
func (p *DockerMySQLProvisioner) StartOnVolume(ctx context.Context, projectID, image string, plan config.TierConfig) (string, error) {
	spec, err := MySQLContainerSpec(projectID, image, plan)
	if err != nil {
		return "", err
	}
	if p.hostPorts != nil {
		port, err := p.hostPorts.Allocate(ctx, projectID)
		if err != nil {
			return "", fmt.Errorf("host port of %s: %w", projectID, err)
		}
		spec.Ports[strconv.Itoa(mysqlPort)] = strconv.Itoa(port)
	}
	volumes, err := p.volumes()
	if err != nil {
		return "", err
	}
	if err := volumes.CreateVolume(ctx, spec.DataVolumeName, projectID); err != nil {
		return "", err
	}
	if _, err := p.docker.CreateContainerSpec(ctx, spec); err != nil {
		return "", fmt.Errorf("create container: %w", err)
	}
	// The certificate names the container, which is what clients dial.
	if err := writeMySQLTLS(ctx, p.docker, spec.Name); err != nil {
		return spec.Name, err
	}
	if err := p.start(ctx, spec.Name); err != nil {
		return spec.Name, fmt.Errorf("start container: %w", err)
	}
	return spec.Name, p.AwaitServing(ctx, spec.Name)
}

// start starts the container, waiting out a host port its predecessor has
// just freed.
func (p *DockerMySQLProvisioner) start(ctx context.Context, container string) error {
	return StartHoldingPort(ctx, p.docker, p.readyPoller, container)
}

// AwaitServing returns once a query answers over the socket.
func (p *DockerMySQLProvisioner) AwaitServing(ctx context.Context, container string) error {
	if err := AwaitStart(ctx, p.docker, container, p.watch, func(ctx context.Context) (bool, error) {
		return p.serving(ctx, container), nil
	}); err != nil {
		return fmt.Errorf("wait for mysql to answer: %w", err)
	}
	return nil
}

// serving reports whether the container runs and mysqld answers a query.
func (p *DockerMySQLProvisioner) serving(ctx context.Context, container string) bool {
	status, err := p.docker.ContainerStatus(ctx, container)
	if err != nil || status != containerRunning {
		return false
	}
	code, err := p.docker.ExecInContainer(ctx, container, append(mysqlRootClient(), "-e", "SELECT 1"))
	return err == nil && code == 0
}

// GetStatus is the observed state: the container and a real query.
func (p *DockerMySQLProvisioner) GetStatus(ctx context.Context, namespace, _ string) (*ProvisioningStatus, error) {
	if p.serving(ctx, namespace) {
		return &ProvisioningStatus{Phase: PhaseRunning, Ready: true, Message: containerRunning}, nil
	}
	status, err := p.docker.ContainerStatus(ctx, namespace)
	if err != nil {
		return nil, err
	}
	return &ProvisioningStatus{Phase: PhasePending, Message: status}, nil
}

// ConfigureBackup has nothing to do: the platform takes a single host's
// MySQL backups on the plan's interval.
func (p *DockerMySQLProvisioner) ConfigureBackup(context.Context, string, string, string, int) error {
	return nil
}

// StopReplication has nothing to stop: a single host runs no CDC watcher.
func (p *DockerMySQLProvisioner) StopReplication(context.Context, string, string) error { return nil }

// RequireHostFirewall answers ErrHostFirewallDown unless the database could start now.
func (p *DockerMySQLProvisioner) RequireHostFirewall(ctx context.Context) error {
	return RequireHostFirewall(ctx, p.docker)
}

// WaitHostFirewall waits within poller for the database to be able to start.
func (p *DockerMySQLProvisioner) WaitHostFirewall(ctx context.Context, poller Poller) error {
	return WaitHostFirewall(ctx, p.docker, poller)
}

// Pause stops the container, keeping its volume, and returns once it is
// observed stopped.
func (p *DockerMySQLProvisioner) Pause(ctx context.Context, namespace, _ string) error {
	if namespace == "" {
		return fmt.Errorf("docker pause: the project's container is not recorded")
	}
	if err := p.docker.StopContainer(ctx, namespace); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	return p.stopPoller.WaitUntilClear(ctx, "running container "+namespace, func(ctx context.Context) ([]string, error) {
		return p.stillRunning(ctx, namespace)
	})
}

func (p *DockerMySQLProvisioner) stillRunning(ctx context.Context, container string) ([]string, error) {
	status, err := p.docker.ContainerStatus(ctx, container)
	if err != nil || status != containerRunning {
		return nil, err
	}
	return []string{container}, nil
}

// Resume starts the container and returns once mysqld answers.
func (p *DockerMySQLProvisioner) Resume(ctx context.Context, namespace, _ string) error {
	if namespace == "" {
		return fmt.Errorf("docker resume: the project's container is not recorded")
	}
	if err := p.start(ctx, namespace); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	return p.AwaitServing(ctx, namespace)
}

// WorkloadStopped reports whether the container is not running; one the
// engine no longer knows is stopped as far as the project is concerned.
func (p *DockerMySQLProvisioner) WorkloadStopped(ctx context.Context, namespace, _ string) (bool, error) {
	running, err := p.stillRunning(ctx, namespace)
	if err != nil {
		return false, fmt.Errorf("container status: %w", err)
	}
	return len(running) == 0, nil
}

// StartOverData starts the project's database again over the data volume it has.
// found is false when there is no volume any more, so no data to bring back.
func (p *DockerMySQLProvisioner) StartOverData(ctx context.Context, projectID, image string, plan config.TierConfig) (bool, error) {
	volumes, err := p.volumes()
	if err != nil {
		return false, err
	}
	if _, err := volumes.VolumeLabels(ctx, MySQLVolumeName(projectID)); errors.Is(err, ErrVolumeNotFound) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("read the data volume: %w", err)
	}
	name := MySQLContainerName(projectID)
	status, err := p.docker.ContainerStatus(ctx, name)
	if err != nil {
		return true, fmt.Errorf("container status: %w", err)
	}
	if status == containerNotFound {
		_, err = p.StartOnVolume(ctx, projectID, image, plan)
		return true, err
	}
	if status != containerRunning {
		if err := p.start(ctx, name); err != nil {
			return true, fmt.Errorf("start container: %w", err)
		}
	}
	return true, p.AwaitServing(ctx, name)
}

// Deprovision removes the container with its volume and returns once it is
// observed gone. An absent container counts as removed.
func (p *DockerMySQLProvisioner) Deprovision(ctx context.Context, namespace, projectID string) error {
	// A build that failed before recording the container id left the admitted
	// namespace on the row; the container is still named for the project.
	containers := []string{MySQLContainerName(projectID)}
	if namespace != "" && namespace != containers[0] {
		containers = append(containers, namespace)
	}
	for _, container := range containers {
		if err := p.RemoveContainer(ctx, container); err != nil {
			return err
		}
	}
	if err := p.removeVolume(ctx, projectID); err != nil {
		return err
	}
	if p.hostPorts == nil {
		return nil
	}
	if err := p.hostPorts.Release(ctx, projectID); err != nil {
		return fmt.Errorf("release the host port of %s: %w", projectID, err)
	}
	return nil
}

// RemoveData removes the project's container and its data, leaving its host
// port held: an in-place restore starts from empty under the same name.
func (p *DockerMySQLProvisioner) RemoveData(ctx context.Context, projectID string) error {
	if err := p.RemoveContainer(ctx, MySQLContainerName(projectID)); err != nil {
		return err
	}
	return p.removeVolume(ctx, projectID)
}

// ReplaceImage recreates the project's container on image over the same data
// and port, and returns once mysqld answers; mysqld upgrades the data
// dictionary of a newer minor version itself.
// What the replacement needs is checked first, so a refusal leaves the old
// container serving.
func (p *DockerMySQLProvisioner) ReplaceImage(ctx context.Context, projectID, image string, plan config.TierConfig) error {
	spec, err := MySQLContainerSpec(projectID, image, plan)
	if err != nil {
		return err
	}
	if err := p.replacementCanStart(ctx, spec); err != nil {
		return fmt.Errorf("the %s container was kept: %w", projectID, err)
	}
	if err := p.RemoveContainer(ctx, spec.Name); err != nil {
		return err
	}
	_, err = p.StartOnVolume(ctx, projectID, image, plan)
	return err
}

// replacementCanStart checks that the data volume exists and that the engine
// proxy will mount it into spec's container (EXC-682), and pulls the image.
func (p *DockerMySQLProvisioner) replacementCanStart(ctx context.Context, spec ContainerSpec) error {
	volumes, err := p.volumes()
	if err != nil {
		return err
	}
	labels, err := volumes.VolumeLabels(ctx, spec.DataVolumeName)
	if errors.Is(err, ErrVolumeNotFound) {
		return fmt.Errorf("the data volume %s does not exist", spec.DataVolumeName)
	}
	if err != nil {
		return err
	}
	if labels[excalibaseLabel] != "true" {
		return fmt.Errorf("the data volume %s is not one provisioning manages", spec.DataVolumeName)
	}
	owners := engineproxy.VolumeOwners(MySQLVolumePrefix, spec.DataVolumeName, labels)
	if err := engineproxy.CheckVolumeOwner(spec.DataVolumeName, owners, containerLabels(spec)); err != nil {
		return err
	}
	return volumes.EnsureImage(ctx, spec.Image)
}

func (p *DockerMySQLProvisioner) removeVolume(ctx context.Context, projectID string) error {
	volumes, err := p.volumes()
	if err != nil {
		return err
	}
	return volumes.RemoveVolume(ctx, MySQLVolumeName(projectID))
}

// RemoveContainer stops and removes a container and waits until it is gone.
func (p *DockerMySQLProvisioner) RemoveContainer(ctx context.Context, container string) error {
	status, err := p.docker.ContainerStatus(ctx, container)
	if err != nil {
		return fmt.Errorf("container status: %w", err)
	}
	if status == containerNotFound {
		return nil
	}
	if err := p.docker.StopContainer(ctx, container); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	if err := p.docker.RemoveContainer(ctx, container); err != nil {
		return fmt.Errorf("remove container: %w", err)
	}
	return p.stopPoller.WaitUntilClear(ctx, "container "+container, func(ctx context.Context) ([]string, error) {
		status, err := p.docker.ContainerStatus(ctx, container)
		if err != nil || status == containerNotFound {
			return nil, err
		}
		return []string{container + " (" + status + ")"}, nil
	})
}

// RemoveDatabase removes a database added to a project: on a single host the
// container is the database.
func (p *DockerMySQLProvisioner) RemoveDatabase(ctx context.Context, namespace, projectID string) error {
	return p.Deprovision(ctx, namespace, projectID)
}
