package provisioner

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"log"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// A single host runs each Postgres project's CDC watcher as a container of its
// own, as Kubernetes runs it as a pod (EXC-612): it reads the project's
// replication slot over the tenants network and publishes to NATS over the bus
// network, which the engine proxy admits for the watcher image alone.

// DockerWatcherConfig is what every project's watcher shares. An empty Image
// runs no watcher.
type DockerWatcherConfig struct {
	// Image is the digest-pinned watcher image the engine proxy admits to Network.
	Image string
	// DocumentImage is the digest-pinned image a DocumentDB project's
	// document watcher runs (EXC-929); empty refuses to run one.
	DocumentImage string
	NatsURL       string
	// Network is the bus network NATS listens on.
	Network string
	Stream  string
}

const (
	watcherConfigDir  = "etc/watcher"
	watcherConfigPath = "/" + watcherConfigDir + "/config.json"
	// watcherUID is the distroless image's nonroot user, which reads the config.
	watcherUID  = 65532
	watcherUser = "65532:65532"
)

// The watcher's size on Kubernetes: a limit of 256Mi and 200m.
var watcherLimits = ContainerLimits{MemoryBytes: 256 << 20, NanoCPUs: 200_000_000}

var errWatcherSpecIncomplete = errors.New("watcher spec needs the project, database, host and cdc_watcher login")

// SetWatcher configures the watcher every project runs.
func (p *DockerPostgreSQLProvisioner) SetWatcher(config DockerWatcherConfig) { p.watcher = config }

// WatcherContainerName is the project's watcher container.
func WatcherContainerName(projectID string) string {
	return domain.NewInfraNames(projectID).DockerContainer("watcher")
}

// DeployWatcher (re)creates the project's watcher and starts it. A previous
// watcher is removed first, so a resume or a restore starts from the
// credentials just read and the slot is taken over, never duplicated.
func (p *DockerPostgreSQLProvisioner) DeployWatcher(ctx context.Context, spec WatcherSpec) error {
	if p.watcher.Image == "" {
		return nil
	}
	if spec.ProjectID == "" || spec.DBName == "" || spec.Host == "" || spec.Username == "" || spec.Password == "" {
		return errWatcherSpecIncomplete
	}
	return p.runWatcher(ctx, WatcherContainerName(spec.ProjectID), p.watcher.Image, watcherConfigFile(p.watcher, spec))
}

// DocumentWatcherImageSet refuses before any change when no document watcher
// image is pinned: the set-up could not finish.
func (p *DockerPostgreSQLProvisioner) DocumentWatcherImageSet() error {
	if p.watcher.DocumentImage == "" {
		return ErrDocumentWatcherImageUnset
	}
	return nil
}

// DeployDocumentWatcher (re)creates a DocumentDB project's document watcher
// beside its row watcher (EXC-929), reading the DocumentDB database in the
// watcher's documentdb mode. The caller has run the realtime SQL.
func (p *DockerPostgreSQLProvisioner) DeployDocumentWatcher(ctx context.Context, spec WatcherSpec) error {
	if p.watcher.DocumentImage == "" {
		return ErrDocumentWatcherImageUnset
	}
	spec.DBName = config.DocumentDBDatabase
	if spec.ProjectID == "" || spec.Host == "" || spec.Username == "" || spec.Password == "" {
		return errWatcherSpecIncomplete
	}
	file := watcherConfigFile(p.watcher, spec)
	file["postgres"] = documentWatcherFileSettings(file["postgres"])
	return p.runWatcher(ctx, DocumentWatcherContainerName(spec.ProjectID), p.watcher.DocumentImage, file)
}

// documentWatcherFileSettings turns the row watcher's settings to document
// mode, as documentWatcherPostgres does the chart's. A single host's NATS is
// one server: the names bucket keeps one copy.
func documentWatcherFileSettings(rows map[string]any) map[string]any {
	documents := make(map[string]any, len(rows)+4)
	for key, value := range rows {
		documents[key] = value
	}
	documents["mode"] = documentWatcherMode
	documents["slot_name"] = config.DocumentDBWatcherSlot
	documents["publication_name"] = config.DocumentDBWatcherPublication
	documents["create_publication"] = false
	documents["capture_ddl"] = false
	documents["snapshot_mode"] = "none"
	documents["names_bucket"] = config.DocumentDBWatcherNamesBucket
	documents["names_replicas"] = 1
	return documents
}

// DocumentWatcherContainerName is a DocumentDB project's document watcher.
func DocumentWatcherContainerName(projectID string) string {
	return domain.NewInfraNames(projectID).DockerContainer("docwatcher")
}

// runWatcher replaces the named watcher container with one running image on
// the given config.
func (p *DockerPostgreSQLProvisioner) runWatcher(ctx context.Context, name, image string, file map[string]map[string]any) error {
	archive, err := watcherArchive(file)
	if err != nil {
		return err
	}
	if err := p.removeObserved(ctx, name); err != nil {
		return fmt.Errorf("remove the previous watcher: %w", err)
	}
	id, err := p.docker.CreateContainerSpec(ctx, ContainerSpec{
		Name:     name,
		Image:    image,
		Cmd:      []string{"--config", watcherConfigPath},
		Limits:   watcherLimits,
		Networks: []string{p.watcher.Network},
		Hardened: true,
		User:     watcherUser,
	})
	if err != nil {
		return fmt.Errorf("create the watcher: %w", err)
	}
	if err := p.docker.CopyToContainer(ctx, id, "/", bytes.NewReader(archive)); err != nil {
		return fmt.Errorf("hand the watcher its config: %w", err)
	}
	if err := p.docker.StartContainer(ctx, id); err != nil {
		return fmt.Errorf("start the watcher: %w", err)
	}
	log.Printf("watcher %s started", name)
	return nil
}

// StopReplication stops the project's watcher, so its replication session
// does not hold the database's shutdown open. A project without one is fine.
func (p *DockerPostgreSQLProvisioner) StopReplication(ctx context.Context, _, projectID string) error {
	for _, name := range []string{WatcherContainerName(projectID), DocumentWatcherContainerName(projectID)} {
		status, err := p.docker.ContainerStatus(ctx, name)
		if err != nil {
			return fmt.Errorf("watcher status: %w", err)
		}
		if status == containerNotFound {
			continue
		}
		if err := p.docker.StopContainer(ctx, name); err != nil {
			return fmt.Errorf("stop the watcher: %w", err)
		}
	}
	return nil
}

// watcherArchive is the tar holding the watcher's config, readable by the
// watcher's user alone. The cdc_watcher password lives in this file, not in
// the container's environment, which any inspect prints.
func watcherArchive(file map[string]map[string]any) ([]byte, error) {
	content, err := json.Marshal(file)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	writer := tar.NewWriter(&buf)
	now := time.Now()
	headers := []*tar.Header{
		{Name: watcherConfigDir + "/", Typeflag: tar.TypeDir, Mode: 0o500, Uid: watcherUID, Gid: watcherUID, ModTime: now},
		{Name: watcherConfigDir + "/config.json", Typeflag: tar.TypeReg, Mode: 0o400, Uid: watcherUID, Gid: watcherUID, ModTime: now, Size: int64(len(content))},
	}
	for _, header := range headers {
		if err := writer.WriteHeader(header); err != nil {
			return nil, err
		}
	}
	if _, err := writer.Write(content); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// watcherConfigFile mirrors the values Kubernetes hands the watcher chart.
func watcherConfigFile(watcher DockerWatcherConfig, spec WatcherSpec) map[string]map[string]any {
	port := spec.Port
	if port == 0 {
		port = 5432
	}
	target := url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(spec.Host, strconv.Itoa(port)),
		Path:     "/" + spec.DBName,
		RawQuery: url.Values{"sslmode": {"disable"}, "replication": {"database"}}.Encode(),
	}
	return map[string]map[string]any{
		"postgres": {
			"enabled":            true,
			"url":                target.String(),
			"username":           spec.Username,
			"password":           spec.Password,
			"slot_name":          "cdc_watcher",
			"publication_name":   "cdc_watcher_pub",
			"create_slot":        true,
			"create_publication": false,
			"capture_ddl":        false,
		},
		"nats": {
			"enabled":        true,
			"url":            watcher.NatsURL,
			"stream_name":    watcher.Stream,
			"subject_prefix": "cdc." + spec.ProjectID,
		},
		"health":  {"port": 8080, "bind_address": watcherHealthBind},
		"metrics": {"enabled": true},
	}
}

// watcherHealthBind keeps a watcher's health port inside its own container.
const watcherHealthBind = "127.0.0.1"

// StopDocumentWatcher stops and removes the project's document watcher
// container; none is fine.
func (p *DockerPostgreSQLProvisioner) StopDocumentWatcher(ctx context.Context, _, projectID string) error {
	name := DocumentWatcherContainerName(projectID)
	status, err := p.docker.ContainerStatus(ctx, name)
	if err != nil {
		return fmt.Errorf("document watcher status: %w", err)
	}
	if status == containerNotFound {
		return nil
	}
	if err := p.docker.StopContainer(ctx, name); err != nil {
		return fmt.Errorf("stop the document watcher: %w", err)
	}
	return p.docker.RemoveContainer(ctx, name)
}
