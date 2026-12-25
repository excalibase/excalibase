package provisioner

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DockerClient abstracts Docker API operations for testability.
type DockerClient interface {
	// CreateContainer creates (does not start) a container held to limits.
	CreateContainer(ctx context.Context, name, image string, env map[string]string, ports map[string]string, limits ContainerLimits) (string, error)
	StartContainer(ctx context.Context, containerID string) error
	StopContainer(ctx context.Context, containerID string) error
	RemoveContainer(ctx context.Context, containerID string) error
	ContainerStatus(ctx context.Context, containerID string) (string, error) // "running", "stopped", "not_found"
	WaitForHealthy(ctx context.Context, containerID string) error
	// ExecInContainer runs cmd inside an already-running container and
	// returns its exit code. Used by database provisioners to probe
	// readiness (e.g. `pg_isready`). Does not capture stdout/stderr —
	// exit code is all the caller needs.
	ExecInContainer(ctx context.Context, containerID string, cmd []string) (int, error)
	// CopyToContainer extracts a tar archive into dstPath inside the
	// (created or running) container. Used by the Docker backup
	// adapter's restore path: stream a base backup tar from S3 →
	// untar into the new container's /var/lib/postgresql/data before
	// it's started so postgres skips initdb and opens the restored
	// data dir directly. content MUST be raw tar (uncompressed) —
	// callers gunzip first.
	CopyToContainer(ctx context.Context, containerID, dstPath string, content io.Reader) error
	// CopyFromContainer returns a tar stream of srcPath inside the
	// container. Used by the backup adapter's WAL-archive upload
	// path: read the contents of /walarchive (where archive_command
	// dropped completed WAL segments), iterate the tar, gzip + upload
	// each entry to S3 so PITR has the WALs to replay on restore.
	CopyFromContainer(ctx context.Context, containerID, srcPath string) (io.ReadCloser, error)
	// CreateContainerSpec creates (does not start) the container spec
	// describes: a command, a data volume, a stop signal, another
	// container's network namespace.
	CreateContainerSpec(ctx context.Context, spec ContainerSpec) (string, error)
	// ContainerState inspects a container; one the engine lacks is not found.
	ContainerState(ctx context.Context, containerID string) (ContainerState, error)
	// ExecInContainerStdin runs cmd with stdin fed to it and returns its
	// output; a non-zero exit is an error carrying the output.
	ExecInContainerStdin(ctx context.Context, containerID string, cmd []string, stdin string) (string, error)
}

// defaultPostgresSuperuser is the well-known username used by the
// official postgres Docker image when POSTGRES_USER is set. It's a
// public default — not a secret. Named here so SAST tools see a const,
// not a string literal that looks like a hardcoded credential.
const defaultPostgresSuperuser = "postgres"

// containerNotFound is the ContainerStatus value for a container the daemon
// does not know about — the state teardown waits for.
const containerNotFound = "not_found"

// containerRunning is the ContainerStatus value for a live container.
const containerRunning = "running"

// postgresReadyTimeout bounds the official image's start; its entrypoint
// initialises the data directory before postgres takes TCP connections.
const postgresReadyTimeout = 30 * time.Second

// DockerPostgreSQLProvisioner provisions PostgreSQL via Docker containers.
type DockerPostgreSQLProvisioner struct {
	docker         DockerClient
	deletionPoller Poller
	// pausePoller bounds the wait for a stopped container to actually
	// leave the running state.
	pausePoller Poller
	// startPoller bounds the wait for a held host port to come free.
	startPoller Poller
	// hostPorts holds each project's host port (EXC-593); nil publishes on
	// any free port.
	hostPorts HostPortAllocator
	// watcher is the CDC watcher every project runs (docker_watcher.go).
	watcher DockerWatcherConfig
	// queryStats turns pg_stat_statements on in the projects it creates (EXC-673).
	queryStats bool
	// documentDBRealtime sets new DocumentDB projects up for realtime (EXC-929).
	documentDBRealtime bool
}

func NewDockerPostgreSQLProvisioner(docker DockerClient) *DockerPostgreSQLProvisioner {
	return &DockerPostgreSQLProvisioner{
		docker:         docker,
		deletionPoller: NewPoller(defaultDeletionPoll, defaultDeletionTimeout),
		pausePoller:    NewPoller(defaultDeletionPoll, defaultDeletionTimeout),
		startPoller:    NewPoller(time.Second, postgresReadyTimeout),
	}
}

// SetHostPorts publishes every project on the host port it holds.
func (p *DockerPostgreSQLProvisioner) SetHostPorts(ports HostPortAllocator) { p.hostPorts = ports }

// SetStartPoller overrides how long a start waits for a held port.
func (p *DockerPostgreSQLProvisioner) SetStartPoller(poller Poller) { p.startPoller = poller }

// HostPort is the host port the project's Postgres publishes 5432 on; ""
// where projects publish on any free port.
func (p *DockerPostgreSQLProvisioner) HostPort(ctx context.Context, projectID string) (string, error) {
	return heldPort(ctx, p.hostPorts, projectID)
}

// DocumentDBPorts are the host ports the project's DocumentDB publishes on.
func (p *DockerPostgreSQLProvisioner) DocumentDBPorts(ctx context.Context, projectID string) (DocumentDBPorts, error) {
	return HeldDocumentDBPorts(ctx, p.hostPorts, projectID)
}

// StartHoldingPort starts one of this host's database containers.
func (p *DockerPostgreSQLProvisioner) StartHoldingPort(ctx context.Context, container string) error {
	return StartHoldingPort(ctx, p.docker, p.startPoller, container)
}

// SetDeletionPoller overrides how long teardown waits for the project's
// container to actually disappear.
func (p *DockerPostgreSQLProvisioner) SetDeletionPoller(poller Poller) {
	p.deletionPoller = poller
}

func (p *DockerPostgreSQLProvisioner) SupportedType() domain.DatabaseType {
	return domain.PostgreSQL
}

func (p *DockerPostgreSQLProvisioner) Provision(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, cb StageCallback) (*ProvisioningResult, error) {
	cb(domain.StageValidating)
	owner, err := ownerOf(req)
	if err != nil {
		return nil, err
	}
	if req.DocumentDB {
		return p.provisionDocumentDB(ctx, req, tier, owner, cb)
	}

	// EXC-408: the major comes from the request. No implicit default — a
	// request that names none, or one the catalogue does not list, is refused
	// before any container exists.
	image, err := config.DockerPostgresImage(req.PostgresVersion)
	if err != nil {
		return nil, err
	}
	limits, err := LimitsForTier(tier)
	if err != nil {
		return nil, err
	}

	dbName := databaseNameOrDefault(req.DatabaseName)
	superuserPassword := generatePassword()

	// Stage: Container creation
	cb(domain.StageContainerCreation)

	containerName := DatabaseContainerName(req.ProjectName)
	env := map[string]string{
		"POSTGRES_DB":       dbName,
		"POSTGRES_USER":     defaultPostgresSuperuser,
		"POSTGRES_PASSWORD": superuserPassword,
	}
	hostPort, err := p.HostPort(ctx, req.ProjectName)
	if err != nil {
		return nil, fmt.Errorf("hold the project's host port: %w", err)
	}
	ports := map[string]string{"5432": hostPort}

	containerID, err := CreateOnNewDataVolume(ctx, p.docker, ContainerSpec{
		Name: containerName, Image: image, Env: env, Ports: ports, Limits: limits,
		Cmd: PostgresCommand(tier), Project: req.ProjectName, DataVolume: PostgresDataMount,
	})
	if err != nil {
		return nil, fmt.Errorf("create container: %w", err)
	}

	if err := p.StartHoldingPort(ctx, containerID); err != nil {
		return nil, fmt.Errorf("start container: %w", err)
	}

	// Stage: Wait for ready — container running AND Postgres accepting
	// connections. Docker's healthcheck (if any) only says the container
	// is up; pg_isready confirms Postgres finished its own init and is
	// listening on 5432. Without this probe, a fast invoke right after
	// Provision could race against Postgres startup.
	cb(domain.StageWaitingForReady)
	if err := p.startDatabase(ctx, containerID, dbName, postgresReadyTimeout); err != nil {
		return nil, err
	}
	if err := p.setCreationSettings(ctx, containerID, dbName, tier, postgresReadyTimeout); err != nil {
		return nil, err
	}
	if p.queryStats {
		if err := p.EnableQueryStats(ctx, containerID); err != nil {
			return nil, err
		}
	}

	// Stage: Credential generation
	cb(domain.StageCredentialGeneration)
	if err := p.enableArchive(ctx, req, containerID, dbName, PostgresImageOwner, postgresReadyTimeout, tier); err != nil {
		return nil, err
	}

	ownerPassword, err := p.createOwner(ctx, containerID, dbName, owner)
	if err != nil {
		return nil, err
	}
	if err := p.rejectSuperuserOverNetwork(ctx, containerID, dbName); err != nil {
		return nil, err
	}

	cb(domain.StageCompleted)

	return &ProvisioningResult{
		Host:         containerName,
		Port:         5432,
		DatabaseName: dbName,
		Username:     owner,
		Password:     ownerPassword,
		Namespace:    containerID,
		// The container serves no TLS: it is reached only on the host's own networks.
		SSLMode: "disable",
	}, nil
}

// PostgresCommand starts postgres decoding logically, so realtime's watcher can
// stream it (EXC-612), with the WAL a stalled slot may hold capped as on
// Kubernetes. A tier without a disk size leaves the cap at postgres' default.
func PostgresCommand(tier config.TierConfig) []string {
	command := []string{postgresServer, "-c", "wal_level=logical", "-c", logLinePrefixSetting}
	if walCap, err := tier.SlotWALKeepSize(); err == nil {
		command = append(command, "-c", "max_slot_wal_keep_size="+walCap)
	}
	return command
}

func databaseNameOrDefault(name string) string {
	if name == "" {
		return "app"
	}
	return name
}

// startDatabase waits for the started container to run and its postgres to
// answer queries in dbName.
func (p *DockerPostgreSQLProvisioner) startDatabase(ctx context.Context, containerID, dbName string, timeout time.Duration) error {
	if err := p.docker.WaitForHealthy(ctx, containerID); err != nil {
		return fmt.Errorf("wait for healthy: %w", err)
	}
	if err := p.waitForPostgresReady(ctx, containerID, dbName, timeout); err != nil {
		return fmt.Errorf("wait for postgres ready: %w", err)
	}
	return nil
}

// Pause stops the project's containers, a DocumentDB gateway before its
// database, and returns only once the daemon reports none of them running.
// StopContainer returning is not proof the process is down — postgres gets a
// shutdown grace period.
func (p *DockerPostgreSQLProvisioner) Pause(ctx context.Context, namespace, projectID string) error {
	if namespace == "" {
		return fmt.Errorf("docker pause: container id missing on instance.Namespace")
	}
	containers, err := p.projectContainers(ctx, namespace, projectID)
	if err != nil {
		return err
	}
	for _, id := range containers {
		if err := p.docker.StopContainer(ctx, id); err != nil {
			return fmt.Errorf("stop container: %w", err)
		}
	}
	return p.pausePoller.WaitUntilClear(ctx, "running container "+namespace,
		func(ctx context.Context) ([]string, error) { return p.running(ctx, containers) })
}

// projectContainers are the project's containers in stopping order: its
// DocumentDB gateway, if it has one, then its database.
func (p *DockerPostgreSQLProvisioner) projectContainers(ctx context.Context, namespace, projectID string) ([]string, error) {
	if projectID == "" {
		return nil, fmt.Errorf("docker: project id missing for container %s", namespace)
	}
	gateway := DocumentDBGatewayName(projectID)
	status, err := p.docker.ContainerStatus(ctx, gateway)
	if err != nil {
		return nil, fmt.Errorf("container status: %w", err)
	}
	if status == containerNotFound {
		return []string{namespace}, nil
	}
	return []string{gateway, namespace}, nil
}

// running lists the containers still in the running state.
func (p *DockerPostgreSQLProvisioner) running(ctx context.Context, containers []string) ([]string, error) {
	var still []string
	for _, id := range containers {
		status, err := p.docker.ContainerStatus(ctx, id)
		if err != nil {
			return nil, err
		}
		if status == containerRunning {
			still = append(still, id+" ("+status+")")
		}
	}
	return still, nil
}

// WorkloadStopped reports whether every container of the project has left
// the running state. A container the daemon no longer knows about is stopped
// as far as the project is concerned.
func (p *DockerPostgreSQLProvisioner) WorkloadStopped(ctx context.Context, namespace, projectID string) (bool, error) {
	if namespace == "" {
		return false, fmt.Errorf("docker workload state: container id missing on instance.Namespace")
	}
	containers, err := p.projectContainers(ctx, namespace, projectID)
	if err != nil {
		return false, err
	}
	still, err := p.running(ctx, containers)
	if err != nil {
		return false, fmt.Errorf("container status: %w", err)
	}
	return len(still) == 0, nil
}

// SetPausePoller overrides how long a pause waits for the container to stop.
func (p *DockerPostgreSQLProvisioner) SetPausePoller(poller Poller) {
	p.pausePoller = poller
}

// Resume starts a previously-paused container and waits for postgres
// to accept queries. Caller must run capacity + tier pre-checks
// before calling so we don't bring up a workload that exceeds limits.
// A DocumentDB gateway is restarted after its database, whose restart gave
// the pair a new network namespace.
func (p *DockerPostgreSQLProvisioner) Resume(ctx context.Context, namespace, projectID string) error {
	if namespace == "" {
		return fmt.Errorf("docker resume: container id missing on instance.Namespace")
	}
	containers, err := p.projectContainers(ctx, namespace, projectID)
	if err != nil {
		return err
	}
	if err := p.StartHoldingPort(ctx, namespace); err != nil {
		return fmt.Errorf("start container: %w", err)
	}
	if err := p.docker.WaitForHealthy(ctx, namespace); err != nil {
		return fmt.Errorf("wait healthy after resume: %w", err)
	}
	if err := p.awaitAccepting(ctx, namespace); err != nil {
		return err
	}
	if len(containers) == 1 {
		return nil
	}
	if err := RestartDocumentDBGateway(ctx, p.docker, projectID); err != nil {
		return fmt.Errorf("restart the DocumentDB gateway after resume: %w", err)
	}
	return nil
}

// pgIsReadyTool is the readiness probe of a Postgres container.
const pgIsReadyTool = "pg_isready"

// awaitAccepting waits until Postgres answers over TCP: a container the daemon reports running may still be
// replaying its WAL, and whoever resumed it reads it next (a held backup dumps it).
func (p *DockerPostgreSQLProvisioner) awaitAccepting(ctx context.Context, container string) error {
	probe := []string{pgIsReadyTool, "-h", watcherHealthBind, "-U", "postgres"}
	var last error
	err := p.startPoller.WaitUntilReady(ctx, "postgres of "+container+" to accept connections", func(ctx context.Context) (bool, error) {
		code, err := p.docker.ExecInContainer(ctx, container, probe)
		last = err
		return err == nil && code == 0, nil
	})
	if err != nil && last != nil {
		return fmt.Errorf("%w: %w", err, last)
	}
	return err
}

// keptByUpgrades finds the old containers major upgrades left. Each holds a whole
// copy of the data and a dump with every password hash, and the runs naming them
// go with the project's row, so they are looked for by name.
func (p *DockerPostgreSQLProvisioner) keptByUpgrades(ctx context.Context, projectID string) ([]string, error) {
	lister, ok := p.docker.(ManagedContainerLister)
	if !ok {
		return nil, nil
	}
	names, err := lister.ManagedContainerNames(ctx)
	if err != nil {
		return nil, fmt.Errorf("find the containers upgrades kept: %w", err)
	}
	var kept []string
	for _, name := range names {
		if strings.HasPrefix(name, preUpgradePrefix(projectID)) {
			kept = append(kept, name)
		}
	}
	return kept, nil
}

// Deprovision removes the project's containers, a DocumentDB gateway first
// (Podman refuses to remove a container another joined), and returns only
// once the daemon reports them gone. A container that is already absent
// counts as removed, so a retried teardown is idempotent.
func (p *DockerPostgreSQLProvisioner) Deprovision(ctx context.Context, namespace, projectID string) error {
	containers, err := p.projectContainers(ctx, namespace, projectID)
	if err != nil {
		return err
	}
	// The watcher goes first: its session would hold the database's stop open.
	containers = append([]string{WatcherContainerName(projectID), DocumentWatcherContainerName(projectID)}, containers...)
	// A provision that failed before recording the container id left the
	// admitted namespace on the row; the container is still named for it.
	if named := DatabaseContainerName(projectID); named != namespace {
		containers = append(containers, named)
	}
	kept, err := p.keptByUpgrades(ctx, projectID)
	if err != nil {
		return err
	}
	for _, id := range append(containers, kept...) {
		if err := p.removeObserved(ctx, id); err != nil {
			return err
		}
	}
	// Also the data of a container removed by hand before this delete.
	if err := RemoveDataVolumes(ctx, p.docker, projectID); err != nil {
		return err
	}
	if p.hostPorts == nil {
		return nil
	}
	if err := p.hostPorts.Release(ctx, projectID); err != nil {
		return fmt.Errorf("release the project's host port: %w", err)
	}
	return nil
}

func (p *DockerPostgreSQLProvisioner) removeObserved(ctx context.Context, id string) error {
	status, err := p.docker.ContainerStatus(ctx, id)
	if err != nil {
		return fmt.Errorf("container status: %w", err)
	}
	if status == containerNotFound {
		return nil
	}
	if err := p.docker.StopContainer(ctx, id); err != nil {
		return fmt.Errorf("stop container: %w", err)
	}
	if err := p.docker.RemoveContainer(ctx, id); err != nil {
		return fmt.Errorf("remove container: %w", err)
	}
	return p.deletionPoller.WaitUntilClear(ctx, "container "+id,
		func(ctx context.Context) ([]string, error) {
			status, err := p.docker.ContainerStatus(ctx, id)
			if err != nil || status == containerNotFound {
				return nil, err
			}
			return []string{id + " (" + status + ")"}, nil
		})
}

func (p *DockerPostgreSQLProvisioner) GetStatus(ctx context.Context, namespace, projectID string) (*ProvisioningStatus, error) {
	status, err := p.docker.ContainerStatus(ctx, namespace)
	if err != nil {
		return nil, err
	}
	return &ProvisioningStatus{
		Phase:   status,
		Ready:   status == containerRunning,
		Message: status,
	}, nil
}

func (p *DockerPostgreSQLProvisioner) ConfigureBackup(ctx context.Context, namespace, projectID, schedule string, retention int) error {
	// Docker mode backup is configured via WAL-G sidecars at the daemon level;
	// the provisioner does not manage backup containers directly.
	return nil
}

// waitForPostgresReady polls Postgres readiness inside the container and
// only returns once the server is accepting real client connections.
//
// pg_isready alone is NOT sufficient: the official postgres:17 image init
// flow temporarily starts Postgres on a unix socket while running its
// initdb / docker-entrypoint-initdb.d scripts, then restarts on TCP. A
// pg_isready exec during that window returns 0 even though TCP and the
// target DB aren't ready yet. The next caller's `psql -U postgres -d app`
// then races against the restart and fails with exit code 2.
//
// Two-phase probe: pg_isready first (cheap), then a real `psql -c "SELECT 1"`
// against the target DB to confirm the rebooted server actually accepts
// queries. Caps at 30s. Runs after WaitForHealthy so the container is up.
func (p *DockerPostgreSQLProvisioner) waitForPostgresReady(ctx context.Context, containerID, dbName string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	// Over TCP: the image's initdb server answers on the socket only, then stops.
	pgIsReady := []string{pgIsReadyTool, "-h", "127.0.0.1", "-U", "postgres", "-d", dbName}
	psqlProbe := []string{"psql", "-U", "postgres", "-d", dbName, "-tAc", "SELECT 1"}
	var lastErr error
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if code, err := p.docker.ExecInContainer(ctx, containerID, pgIsReady); err == nil && code == 0 {
			// pg_isready succeeded — confirm with a real query before declaring ready.
			if code2, err2 := p.docker.ExecInContainer(ctx, containerID, psqlProbe); err2 == nil && code2 == 0 {
				return nil
			} else {
				lastErr = err2
			}
		} else {
			lastErr = err
		}
		time.Sleep(500 * time.Millisecond)
	}
	if lastErr != nil {
		return fmt.Errorf("postgres did not become query-ready within %s: %w", timeout, lastErr)
	}
	return fmt.Errorf("postgres did not become query-ready within %s", timeout)
}

func generatePassword() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// imageFetcher is the part of a Docker client that can pull ahead of a build.
type imageFetcher interface {
	EnsureImage(ctx context.Context, image string) error
}

// PrepareImages fetches what the build will start. A request naming no listed
// version is left for Provision to refuse, as it always has.
func (p *DockerPostgreSQLProvisioner) PrepareImages(ctx context.Context, req domain.ProvisioningRequest) error {
	fetcher, ok := p.docker.(imageFetcher)
	if !ok {
		return nil
	}
	images := []string{}
	if req.DocumentDB {
		image, err := config.DockerDocumentDBImage(req.PostgresVersion)
		if err != nil {
			return nil
		}
		images = append(images, image, config.DocumentDBGatewayImage())
	} else {
		image, err := config.DockerPostgresImage(req.PostgresVersion)
		if err != nil {
			return nil
		}
		images = append(images, image)
	}
	if p.watcher.Image != "" {
		images = append(images, p.watcher.Image)
	}
	for _, image := range images {
		if err := fetcher.EnsureImage(ctx, image); err != nil {
			return err
		}
	}
	return nil
}
