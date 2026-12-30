package dockerapps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/excalibase/provisioning-poc/internal/k8s"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

const (
	// probePath is where the readiness probe is mounted, read-only, from the platform's probe volume.
	probeDir  = ".excalibase"
	probePath = "/" + probeDir + "/probe"
	// edgeCAPath holds the edge's own CA root in an app when the edge issues locally; Node reads it
	// through NODE_EXTRA_CA_CERTS, other runtimes can be pointed at the same file.
	edgeCAPath   = "/" + probeDir + "/edge-ca.crt"
	nodeExtraCAs = "NODE_EXTRA_CA_CERTS"
	// execWait bounds one probe; the probe itself times out after three seconds.
	execWait = 10 * time.Second
)

// listApps lists every app container (running or not) matching the label pairs.
func (r *Runtime) listApps(ctx context.Context, pairs ...string) ([]container.Summary, error) {
	pairs = append([]string{labelComponent, componentApp}, pairs...)
	list, err := r.engine.ContainerList(ctx, container.ListOptions{All: true, Filters: labelFilter(pairs...)})
	if err != nil {
		return nil, fmt.Errorf("list app containers: %w", err)
	}
	return list, nil
}

func nameOf(summary container.Summary) string {
	if len(summary.Names) == 0 {
		return summary.ID
	}
	return strings.TrimPrefix(summary.Names[0], "/")
}

func isUp(summary container.Summary) bool {
	return summary.State == container.StateRunning || summary.State == container.StateRestarting
}

// pullImage pulls on every deploy with the project's own credential: an image
// already on the host must never run for a project that cannot pull it.
func (r *Runtime) pullImage(ctx context.Context, ref string, auth *registryAuth) error {
	if err := pullToEnd(ctx, r.engine, ref, auth.header()); err != nil {
		return fmt.Errorf("%w: %w", k8s.ErrAppImagePull, err)
	}
	return nil
}

// pullToEnd reads the pull's progress stream to its end and reports the first error in it.
func pullToEnd(ctx context.Context, engine Engine, ref, registryAuth string) error {
	stream, err := engine.ImagePull(ctx, ref, image.PullOptions{RegistryAuth: registryAuth})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer stream.Close()
	decoder := json.NewDecoder(stream)
	for {
		var message struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		err := decoder.Decode(&message)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("pull %s: %w", ref, err)
		}
		if message.Error != "" || message.ErrorDetail.Message != "" {
			return fmt.Errorf("pull %s: %s", ref, strings.TrimSpace(message.Error+" "+message.ErrorDetail.Message))
		}
	}
}

func (r *Runtime) appLabels(spec containerSpec, replica int) map[string]string {
	probe, _ := json.Marshal(spec.Probe)
	labels := map[string]string{
		labelManaged: "true", labelComponent: componentApp, labelProject: spec.Project, labelApp: spec.AppID,
		labelAppName: spec.AppName, labelDeploy: spec.DeployID, labelReplica: strconv.Itoa(replica), labelTier: spec.Tier,
		labelCPURequest: strconv.FormatInt(spec.CPURequestMilli, 10), labelMemoryRequest: strconv.FormatInt(spec.MemoryRequest, 10),
		labelPort: strconv.Itoa(spec.Port), labelProbe: string(probe),
	}
	if spec.Preview {
		labels[labelPreview] = "true"
		if spec.PreviewDatabase {
			labels[labelPreviewDatabase] = "true"
		}
	}
	if spec.DiskClaim != "" {
		labels[labelDisk], labels[labelDiskMount] = spec.DiskClaim, spec.DiskMountPath
		if r.opts.DiskNoexec {
			labels[labelDiskNoexec] = "true"
		}
	}
	if spec.EgressBitsPerSecond > 0 {
		labels[labelEgressBPS] = strconv.FormatInt(spec.EgressBitsPerSecond, 10)
	}
	if spec.Slot != "" {
		labels[labelSlot] = spec.Slot
	}
	return withUsernsLabel(labels, spec.Userns)
}

// unsandboxedCapabilities: gosu, su-exec and setpriv need these to drop from root
// to the image's user; NET_RAW, SETPCAP, SETFCAP, MKNOD and the rest stay dropped.
var unsandboxedCapabilities = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETUID", "SETGID", "NET_BIND_SERVICE"}

// hostConfig is the app's isolation: its sandbox, its project's network, its
// tier's limits, and nothing of the host's.
func (r *Runtime) hostConfig(spec containerSpec, probeVolume string, imageVolumes []string) (*container.HostConfig, error) {
	tmpfs, err := r.scratchMounts(spec, imageVolumes)
	if err != nil {
		return nil, err
	}
	pids := appPidsLimit
	host := &container.HostConfig{
		NetworkMode:   container.NetworkMode(r.appNetwork(spec)),
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		SecurityOpt:   []string{"no-new-privileges"},
		Runtime:       r.opts.SandboxRuntime,
		// ndots:1 tries the search list first for a bare name, on glibc and musl alike.
		DNSSearch:  []string{engineproxy.AppServiceDomain},
		DNSOptions: []string{"ndots:1"},
		Resources: container.Resources{
			Memory: spec.MemoryBytes, MemorySwap: spec.MemoryBytes, NanoCPUs: spec.NanoCPUs, PidsLimit: &pids,
		},
		// The root is read-only, so an app writes only /tmp and the image's own VOLUME paths (capped
		// tmpfs, in memory) and its disk, whatever storage engine or sandbox sits under it (EXC-732).
		ReadonlyRootfs: true,
		Tmpfs:          tmpfs,
		LogConfig:      r.logConfig(),
		// The probe and the edge CA arrive read-only from a volume of the platform's own.
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: probeVolume, Target: "/" + probeDir, ReadOnly: true,
			VolumeOptions: &mount.VolumeOptions{NoCopy: true}}},
	}
	// Inside the sandbox an app keeps what Kubernetes gives it; without one it keeps
	// only what an image needs to step down from root and to bind a low port.
	if r.opts.SandboxRuntime != "" {
		host.CapDrop = []string{"NET_RAW"}
	} else {
		host.CapDrop, host.CapAdd = []string{"ALL"}, slices.Clone(unsandboxedCapabilities)
	}
	if spec.Userns != nil {
		host.UsernsMode = spec.Userns.mode()
	}
	if spec.DiskClaim != "" {
		r.mountDisk(host, spec)
	}
	return host, nil
}

// serviceAlias is the name the app's siblings reach it by. One of the platform's own hosts is refused, and so is a
// name under the platform's prefix, which a database answers to: as the engine proxy would refuse both.
func (r *Runtime) serviceAlias(appName string) (string, error) {
	alias := appName + "." + engineproxy.AppServiceDomain
	if strings.HasPrefix(appName, managedPrefix) {
		return "", domain.Refuse(ErrUnsupportedWorkload, "app name %q starts with %q, which the platform keeps", appName, managedPrefix)
	}
	if slices.ContainsFunc(r.opts.EdgeAliases, func(host string) bool { return strings.EqualFold(host, alias) }) {
		return "", domain.Refuse(ErrUnsupportedWorkload, "app name %q would answer for the platform host %s", appName, alias)
	}
	return alias, nil
}

// createAppContainer creates one replica with the probe copied in; it is not started.
func (r *Runtime) createAppContainer(ctx context.Context, spec containerSpec, replica int) (string, error) {
	edgeCA, err := r.edgeCA(ctx)
	if err != nil {
		return "", err
	}
	if err := r.refuseBuiltByName(spec.Image); err != nil {
		return "", err
	}
	config := &container.Config{Image: spec.Image, Env: withEdgeCA(spec.Env, edgeCA), Labels: r.appLabels(spec, replica)}
	if len(spec.Args) > 0 {
		config.Cmd = spec.Args
	}
	alias, err := r.serviceAlias(spec.AppName)
	if err != nil {
		return "", err
	}
	aliases := []string{alias}
	if spec.NoAlias {
		aliases = nil
	}
	endpoints := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
		r.appNetwork(spec): {Aliases: aliases},
	}}
	probeVolume, err := r.probeVolume(ctx, edgeCA)
	if err != nil {
		return "", err
	}
	imageVolumes, err := r.imageVolumes(ctx, spec.Image)
	if err != nil {
		return "", err
	}
	host, err := r.hostConfig(spec, probeVolume, imageVolumes)
	if err != nil {
		return "", err
	}
	name := appContainerName(spec.Project, spec.AppID, spec.DeployID, replica)
	created, err := r.engine.ContainerCreate(ctx, config, host, endpoints, nil, name)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", name, err)
	}
	if err := r.joinPreviewDatabase(ctx, spec, created.ID); err != nil {
		return "", err
	}
	return created.ID, nil
}

// edgeCA is the edge's own CA root when it issues locally, else nil: then a public CA signs its certificates.
func (r *Runtime) edgeCA(ctx context.Context) ([]byte, error) {
	if !r.opts.EdgeIssuesLocally || r.opts.EdgeCA == nil {
		return nil, nil
	}
	root, err := r.opts.EdgeCA(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the edge's CA root for the app: %w", err)
	}
	return root, nil
}

// withEdgeCA points Node at the edge's CA root, unless the app names its own extra CAs.
func withEdgeCA(env []string, edgeCA []byte) []string {
	if edgeCA == nil || slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, nodeExtraCAs+"=") }) {
		return env
	}
	return append(slices.Clone(env), nodeExtraCAs+"="+edgeCAPath)
}

// probeReady runs the probe inside the container; any failure to run it is "not ready".
func (r *Runtime) probeReady(ctx context.Context, id string, probe probeSpec) bool {
	exec, err := r.engine.ContainerExecCreate(ctx, id, container.ExecOptions{Cmd: append([]string{probePath}, probe.args()...)})
	if err != nil {
		return false
	}
	// Detached: Podman refuses an attached start of an exec that attaches no stream.
	if err := r.engine.ContainerExecStart(ctx, exec.ID, container.ExecStartOptions{Detach: true}); err != nil {
		return false
	}
	deadline := time.Now().Add(execWait)
	for time.Now().Before(deadline) {
		inspect, err := r.engine.ContainerExecInspect(ctx, exec.ID)
		if err != nil {
			return false
		}
		if !inspect.Running {
			return inspect.ExitCode == 0
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

func probeOf(labels map[string]string) (probeSpec, bool) {
	var probe probeSpec
	if err := json.Unmarshal([]byte(labels[labelProbe]), &probe); err != nil || probe.Port == 0 {
		return probeSpec{}, false
	}
	return probe, true
}

func (r *Runtime) start(ctx context.Context, ids []string) error {
	for _, id := range ids {
		if err := r.engine.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
			return fmt.Errorf("start %s: %w", id, err)
		}
	}
	return r.shapeStarted(ctx, ids)
}

func (r *Runtime) stop(ctx context.Context, id string) error {
	timeout := appStopSeconds
	if err := r.engine.ContainerStop(ctx, id, container.StopOptions{Timeout: &timeout}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("stop %s: %w", id, err)
	}
	return nil
}

func (r *Runtime) remove(ctx context.Context, id string) error {
	// RemoveVolumes takes the container's anonymous volumes (the probe's) and never a named one: the app's disk stays.
	if err := r.engine.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove %s: %w", id, err)
	}
	return nil
}

// retire stops each container gracefully, then removes it.
func (r *Runtime) retire(ctx context.Context, containers []container.Summary) error {
	var errs []error
	for _, summary := range containers {
		if isUp(summary) {
			if err := r.stop(ctx, summary.ID); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := r.remove(ctx, summary.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// where keeps the containers keep accepts.
func where(list []container.Summary, keep func(container.Summary) bool) []container.Summary {
	return slices.DeleteFunc(slices.Clone(list), func(summary container.Summary) bool { return !keep(summary) })
}

// diskNoexecOptions are the per-mount options of an app disk on a runtime that takes them: a binary
// the app wrote there cannot be run, so it cannot be the command, a preloaded library or an agent (EXC-844).
const diskNoexecOptions = "noexec,nosuid,nodev"

// mountDisk puts the app's disk in the host config. Podman takes the options per mount, as a bind
// of the named volume; Docker has no such option and keeps the plain volume mount.
func (r *Runtime) mountDisk(host *container.HostConfig, spec containerSpec) {
	volume := r.volumeName(spec.DiskClaim)
	if r.opts.DiskNoexec {
		host.Binds = append(host.Binds, volume+":"+spec.DiskMountPath+":"+diskNoexecOptions)
		return
	}
	host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeVolume, Source: volume, Target: spec.DiskMountPath})
}

// joinPreviewDatabase puts a preview the project's record lets read the database on the database network. The record
// decides, not the spec: a spec read back from a container's labels may still hold what the Admin since withdrew.
func (r *Runtime) joinPreviewDatabase(ctx context.Context, spec containerSpec, id string) error {
	if !spec.Preview {
		return nil
	}
	readers, err := r.databaseReaders(spec.Project)
	if err != nil {
		return err
	}
	if !readers[spec.AppID] {
		return nil
	}
	inspect, err := r.engine.NetworkInspect(ctx, r.previewDatabaseNetworkName(spec.Project), network.InspectOptions{})
	if err != nil {
		return fmt.Errorf(readDatabaseNetworkFormat, err)
	}
	if err := r.joinAs(ctx, inspect, id, nil); err != nil {
		return fmt.Errorf("put the preview on the previews' database network: %w", err)
	}
	return nil
}
