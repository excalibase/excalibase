package dockerapps

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/system"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// copiedFile is what a tar header said about a file.
type copiedFile struct {
	mode int64
	uid  int
}

type fakeContainer struct {
	id, name string
	config   container.Config
	host     container.HostConfig
	networks []string
	aliases  map[string][]string // network -> aliases it was connected with
	state    string
	restarts int
	// oomKilled, exitCode and finishedAt are the engine's view of the last stop.
	oomKilled  bool
	exitCode   int
	finishedAt string
	created    time.Time
	files      map[string][]byte
	logs       string
	// starts counts the engine's starts of the container, its own restarts included.
	starts int
}

// startedAt is the engine's StartedAt of the container's latest start.
func (c *fakeContainer) startedAt() string {
	if c.starts == 0 {
		return "0001-01-01T00:00:00Z"
	}
	return fmt.Sprintf("2026-01-01T00:%02d:%02d.000000000Z", c.starts/60, c.starts%60)
}

// hasVolumeAt reports whether path is inside a volume the container mounts.
func (c *fakeContainer) volumeMountAt(path string) (mount.Mount, bool) {
	for _, m := range c.host.Mounts {
		if m.Type == mount.TypeVolume && (path == m.Target || strings.HasPrefix(path, strings.TrimSuffix(m.Target, "/")+"/")) {
			return m, true
		}
	}
	return mount.Mount{}, false
}

func (c *fakeContainer) hasVolumeAt(path string) bool {
	for target := range c.config.Volumes {
		if path == target || strings.HasPrefix(path, strings.TrimSuffix(target, "/")+"/") {
			return true
		}
	}
	for _, m := range c.host.Mounts {
		if m.Type == mount.TypeVolume && (path == m.Target || strings.HasPrefix(path, strings.TrimSuffix(m.Target, "/")+"/")) {
			return true
		}
	}
	return false
}

type fakeNetwork struct {
	options network.CreateOptions
	members []string // container ids
}

// fakeEngine is an in-memory engine: containers, networks, volumes and images
// with just enough behaviour for the runtime's decisions.
type fakeEngine struct {
	removeOptions []container.RemoveOptions
	// imageVolumes are VOLUMEs the test image declares.
	imageVolumes []string
	// failCopy and failImageInspect make those calls fail.
	failCopy, failImageInspect bool
	// filler is the create of the probe volume's filler container, which is removed once it has copied.
	filler *struct {
		name   string
		config container.Config
		host   container.HostConfig
	}
	// volumeFiles are what was copied into each named volume, by volume then path.
	volumeFiles map[string]map[string][]byte
	mu          sync.Mutex
	seq         int
	containers  map[string]*fakeContainer
	networks    map[string]*fakeNetwork
	volumes     map[string]map[string]string
	pulled      []string
	pullAuth    map[string]string
	pullErr     map[string]string
	runtimes    []string
	podman      bool
	// rootful is a Podman run as root, whose bridges have an address on the host.
	rootful bool
	// gatewayMode is how the engine takes an isolated gateway: "" honours it (Docker 28+),
	// "refuse" answers 400 (Docker 27), "ignore" gives the bridge an address anyway (Docker 26).
	gatewayMode string
	// removeErr fails every network removal.
	removeErr error
	// connectErr fails a network connect of the named container, as an engine does for one it is removing.
	connectErr map[string]error
	// disconnectErr fails a network disconnect of the named container, as an engine does for one it is removing.
	disconnectErr map[string]error
	// secretFillers are the containers made to write a function runtime's secret.
	secretFillers []*fakeContainer
	// copiedMeta is the mode and owner of the last file copied into each named volume.
	copiedMeta map[string]copiedFile
	// versionCalls counts ServerVersion calls; failVersionOn (1-based, 0 never) makes that one call fail.
	versionCalls, failVersionOn int
	// inspectErr fails every container inspect, as an engine that cannot answer does.
	inspectErr error
	// networkInspectErr fails every network inspect, as an engine that cannot answer does.
	networkInspectErr error
	// probeOK decides an exec of the probe; nil passes every probe.
	probeOK func(c *fakeContainer) bool
	// failList makes ContainerList fail.
	failList bool
	// volumeOpts are the driver options each volume was created with.
	volumeOpts map[string]map[string]string
	// toolOutput is what a tool container prints for its command.
	toolOutput func(cmd []string) (string, int)
	// waitHang makes a wait for a container's exit never answer, as a command that never ends.
	waitHang bool
	// onCreate sees each container as it is created.
	onCreate func(*fakeContainer)
	execs    map[string]string
	calls    []string
	// created keeps every container ever created, including the ones since removed.
	created []*fakeContainer
	// mostWriters is the most containers that ever ran at once on one named volume.
	mostWriters int
	// failCreateFor fails the create of any container whose name contains it.
	failCreateFor string
	builtLoads
}

func (f *fakeEngine) countCalls(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// restartInPlace is the engine's own restart policy bringing a container back.
func (f *fakeEngine) restartInPlace(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[id]
	c.starts++
	c.state = "running"
}

func newFakeEngine() *fakeEngine {
	return &fakeEngine{
		containers: map[string]*fakeContainer{}, networks: map[string]*fakeNetwork{},
		volumes: map[string]map[string]string{}, pullAuth: map[string]string{}, pullErr: map[string]string{},
		runtimes: []string{"runc", "runsc"}, execs: map[string]string{},
	}
}

func (f *fakeEngine) record(format string, args ...any) {
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
}

func (f *fakeEngine) find(ref string) (*fakeContainer, error) {
	if c, ok := f.containers[ref]; ok {
		return c, nil
	}
	for _, c := range f.containers {
		if c.name == ref {
			return c, nil
		}
	}
	return nil, errdefs.ErrNotFound.WithMessage("no such container " + ref)
}

// addContainer registers a container the runtime did not create, such as a database or the edge.
func (f *fakeEngine) addContainer(id, name string, labels map[string]string) {
	f.containers[id] = &fakeContainer{id: id, name: name, config: container.Config{Labels: labels}, state: "running",
		created: time.Now(), files: map[string][]byte{}}
}

func (f *fakeEngine) Info(context.Context) (system.Info, error) {
	runtimes := map[string]system.RuntimeWithStatus{}
	for _, name := range f.runtimes {
		runtimes[name] = system.RuntimeWithStatus{}
	}
	info := system.Info{NCPU: 8, MemTotal: 16 << 30, Name: "host", Runtimes: runtimes, DriverStatus: f.driverStatus}
	if f.podman && !f.rootful {
		info.SecurityOptions = []string{"name=seccomp", "name=rootless"}
	}
	return info, nil
}

func (f *fakeEngine) ServerVersion(context.Context) (types.Version, error) {
	f.versionCalls++
	if f.failVersionOn > 0 && f.versionCalls == f.failVersionOn {
		return types.Version{}, errors.New("engine version unreadable")
	}
	if f.podman {
		return types.Version{Components: []types.ComponentVersion{{Name: "Podman Engine", Version: "5.8.1"}}}, nil
	}
	return types.Version{Components: []types.ComponentVersion{{Name: "Engine", Version: "29.0"}}}, nil
}

func (f *fakeEngine) ContainerList(_ context.Context, options container.ListOptions) ([]container.Summary, error) {
	if f.failList {
		return nil, errors.New("engine unavailable")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []container.Summary
	for _, c := range f.containers {
		if !options.All && c.state != "running" && c.state != "restarting" {
			continue
		}
		if !matchesLabels(c.config.Labels, options.Filters.Get("label")) {
			continue
		}
		if !mountsVolumes(&c.host, options.Filters.Get("volume")) || !onNetworks(c.networks, options.Filters.Get("network")) {
			continue
		}
		out = append(out, container.Summary{ID: c.id, Names: []string{"/" + c.name}, Labels: c.config.Labels,
			State: c.state, Created: c.created.Unix(), Image: c.config.Image, ImageID: fakeImageID(c.config.Image)})
	}
	slices.SortFunc(out, func(a, b container.Summary) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// mountsVolumes is the engine's volume filter: the container mounts every named volume.
func mountsVolumes(host *container.HostConfig, wanted []string) bool {
	for _, name := range wanted {
		if !slices.ContainsFunc(volumeMounts(host), func(m mount.Mount) bool { return m.Source == name }) {
			return false
		}
	}
	return true
}

func matchesLabels(labels map[string]string, wanted []string) bool {
	for _, want := range wanted {
		key, value, hasValue := strings.Cut(want, "=")
		got, ok := labels[key]
		if !ok || (hasValue && got != value) {
			return false
		}
	}
	return true
}

func (f *fakeEngine) ContainerCreate(_ context.Context, config *container.Config, host *container.HostConfig,
	netCfg *network.NetworkingConfig, _ *ocispec.Platform, name string) (container.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCreateFor != "" && strings.Contains(name, f.failCreateFor) {
		return container.CreateResponse{}, errdefs.ErrUnavailable.WithMessage("create refused " + name)
	}
	if _, err := f.find(name); err == nil {
		return container.CreateResponse{}, errdefs.ErrConflict.WithMessage("name in use " + name)
	}
	if !f.holdsImage(config.Image) && !strings.HasPrefix(config.Image, "tools") {
		return container.CreateResponse{}, errdefs.ErrNotFound.WithMessage("no such image " + config.Image)
	}
	if err := f.checkVolumeMounts(config, host); err != nil {
		return container.CreateResponse{}, err
	}
	if strings.HasSuffix(name, "-fill") {
		f.filler = &struct {
			name   string
			config container.Config
			host   container.HostConfig
		}{name, *config, *host}
	}
	f.seq++
	id := fmt.Sprintf("c%04d", f.seq)
	c := &fakeContainer{id: id, name: name, config: *config, host: *host, state: "created",
		created: time.Now().Add(time.Duration(f.seq) * time.Millisecond), files: map[string][]byte{}}
	if err := f.joinNetworks(c, netCfg); err != nil {
		return container.CreateResponse{}, err
	}
	f.containers[id] = c
	if config.Labels[labelComponent] == componentFunctionFiller {
		// A function secret's filler is told apart: tests of the runtime count the runtimes made.
		f.secretFillers = append(f.secretFillers, c)
	} else {
		f.created = append(f.created, c)
	}
	if f.onCreate != nil {
		f.onCreate(c)
	}
	f.record("create %s", name)
	return container.CreateResponse{ID: id}, nil
}

// checkVolumeMounts is the engine proxy's rule that a container mounts only a volume it owns (EXC-682).
func (f *fakeEngine) checkVolumeMounts(config *container.Config, host *container.HostConfig) error {
	for _, m := range volumeMounts(host) {
		if m.Type != mount.TypeVolume || m.Source == "" {
			continue
		}
		labels, ok := f.volumes[m.Source]
		if !ok {
			return errdefs.ErrNotFound.WithMessage("no such volume " + m.Source)
		}
		check := func() error { return engineproxy.CheckVolumeOwner(m.Source, labels, config.Labels) }
		if labels[engineproxy.SharedReadOnlyLabel] == "true" {
			check = func() error { return engineproxy.CheckSharedMount(m.Source, m.ReadOnly, config.Labels) }
		}
		if err := check(); err != nil {
			return errdefs.ErrPermissionDenied.WithMessage(err.Error())
		}
	}
	return nil
}

func (f *fakeEngine) joinNetworks(c *fakeContainer, netCfg *network.NetworkingConfig) error {
	for net, endpoint := range netCfg.EndpointsConfig {
		if _, ok := f.networks[net]; !ok {
			return errdefs.ErrNotFound.WithMessage("no such network " + net)
		}
		c.networks = append(c.networks, net)
		if endpoint != nil && len(endpoint.Aliases) > 0 {
			c.aliases = map[string][]string{net: slices.Clone(endpoint.Aliases)}
		}
		f.networks[net].members = append(f.networks[net].members, c.id)
	}
	return nil
}

func (f *fakeEngine) ContainerStart(_ context.Context, id string, _ container.StartOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id)
	if err != nil {
		return err
	}
	c.state = "running"
	c.starts++
	f.record("start %s", c.name)
	f.countWriters(c)
	return nil
}

// volumeSources are the named volumes a container mounts.
func volumeSources(c *fakeContainer) []string {
	var sources []string
	for _, m := range c.host.Mounts {
		if m.Type == mount.TypeVolume && m.Source != "" {
			sources = append(sources, m.Source)
		}
	}
	return sources
}

// countWriters notes how many running containers share each named volume c mounts.
func (f *fakeEngine) countWriters(c *fakeContainer) {
	for _, source := range volumeSources(c) {
		running := 0
		for _, other := range f.containers {
			if other.state == "running" && slices.Contains(volumeSources(other), source) {
				running++
			}
		}
		f.mostWriters = max(f.mostWriters, running)
	}
}

func (f *fakeEngine) ContainerStop(_ context.Context, id string, _ container.StopOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id)
	if err != nil {
		return err
	}
	c.state = "exited"
	f.record("stop %s", c.name)
	return nil
}

func (f *fakeEngine) ContainerRemove(_ context.Context, id string, options container.RemoveOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id)
	if err != nil {
		return err
	}
	f.removeOptions = append(f.removeOptions, options)
	for _, net := range f.networks {
		net.members = slices.DeleteFunc(net.members, func(m string) bool { return m == c.id })
	}
	delete(f.containers, c.id)
	f.record("remove %s", c.name)
	return nil
}

func (f *fakeEngine) ContainerInspect(_ context.Context, id string) (container.InspectResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inspectErr != nil {
		return container.InspectResponse{}, f.inspectErr
	}
	c, err := f.find(id)
	if err != nil {
		return container.InspectResponse{}, err
	}
	config, host := c.config, c.host
	// What a real engine adds to an inspected host config, and the proxy refuses on a create.
	host.MaskedPaths, host.ReadonlyPaths = []string{"/proc/kcore"}, []string{"/proc/sys"}
	networks := map[string]*network.EndpointSettings{}
	for _, net := range c.networks {
		networks[net] = &network.EndpointSettings{Aliases: slices.Clone(c.aliases[net])}
	}
	// The engine lists every volume the container will mount: the ones asked for and the image's own.
	var mounts []container.MountPoint
	for target := range config.Volumes {
		mounts = append(mounts, container.MountPoint{Type: mount.TypeVolume, Name: "anon-" + shortHash(target, 8), Destination: target})
	}
	for _, target := range f.imageVolumes {
		if _, covered := host.Tmpfs[path.Clean(target)]; covered {
			continue
		}
		mounts = append(mounts, container.MountPoint{Type: mount.TypeVolume, Name: "anon-" + shortHash(target, 8), Destination: target})
	}
	for _, m := range volumeMounts(&host) {
		mounts = append(mounts, container.MountPoint{Type: m.Type, Name: m.Source, Destination: m.Target})
	}
	return container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: c.id, Name: "/" + c.name, RestartCount: c.restarts, HostConfig: &host,
			State: &container.State{Status: c.state, Running: c.state == "running", Restarting: c.state == "restarting",
				OOMKilled: c.oomKilled, ExitCode: c.exitCode, FinishedAt: c.finishedAt, StartedAt: c.startedAt()}},
		Mounts: mounts, Config: &config, NetworkSettings: &container.NetworkSettings{Networks: networks},
	}, nil
}

func (f *fakeEngine) ContainerLogs(_ context.Context, id string, options container.LogsOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id)
	if err != nil {
		return nil, err
	}
	var framed bytes.Buffer
	writer := stdcopy.NewStdWriter(&framed, stdcopy.Stdout)
	_, _ = writer.Write([]byte(c.logs))
	f.record("logs %s since=%s tail=%s", c.name, options.Since, options.Tail)
	return io.NopCloser(&framed), nil
}

func (f *fakeEngine) ContainerWait(_ context.Context, id string, _ container.WaitCondition) (<-chan container.WaitResponse, <-chan error) {
	results, errs := make(chan container.WaitResponse, 1), make(chan error, 1)
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id)
	if err != nil {
		errs <- err
		return results, errs
	}
	if f.waitHang {
		return results, errs
	}
	output, code := "", 0
	if f.toolOutput != nil {
		output, code = f.toolOutput(append(slices.Clone(c.config.Entrypoint), c.config.Cmd...))
	}
	c.logs, c.state = output, "exited"
	results <- container.WaitResponse{StatusCode: int64(code)}
	return results, errs
}

func (f *fakeEngine) CopyToContainer(_ context.Context, id, dst string, content io.Reader, _ container.CopyToContainerOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCopy {
		return errdefs.ErrUnavailable.WithMessage("copy failed")
	}
	c, err := f.find(id)
	if err != nil {
		return err
	}
	reader := tar.NewReader(content)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(reader)
		if err := f.storeCopied(c, dst, strings.TrimSuffix(dst, "/")+"/"+header.Name, body); err != nil {
			return err
		}
		if m, ok := c.volumeMountAt(dst); ok {
			if f.copiedMeta == nil {
				f.copiedMeta = map[string]copiedFile{}
			}
			f.copiedMeta[m.Source] = copiedFile{mode: header.Mode, uid: header.Uid}
		}
	}
}

// storeCopied is where the engine puts a copied file: into a writable volume mounted at dst, else the
// container's own layer, which a read-only root refuses.
func (f *fakeEngine) storeCopied(c *fakeContainer, dst, path string, body []byte) error {
	if m, ok := c.volumeMountAt(dst); ok {
		if m.ReadOnly {
			return errdefs.ErrPermissionDenied.WithMessage("mounted volume is marked read-only")
		}
		if f.volumeFiles == nil {
			f.volumeFiles = map[string]map[string][]byte{}
		}
		if f.volumeFiles[m.Source] == nil {
			f.volumeFiles[m.Source] = map[string][]byte{}
		}
		f.volumeFiles[m.Source][path] = body
		return nil
	}
	if c.host.ReadonlyRootfs {
		return errdefs.ErrPermissionDenied.WithMessage("container rootfs is marked read-only")
	}
	c.files[path] = body
	return nil
}

func (f *fakeEngine) ContainerExecCreate(_ context.Context, id string, options container.ExecOptions) (container.ExecCreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.find(id)
	if err != nil {
		return container.ExecCreateResponse{}, err
	}
	if c.state != "running" {
		return container.ExecCreateResponse{}, errdefs.ErrConflict.WithMessage("container is not running")
	}
	f.seq++
	execID := fmt.Sprintf("e%04d", f.seq)
	f.execs[execID] = c.id
	return container.ExecCreateResponse{ID: execID}, nil
}

func (f *fakeEngine) ContainerExecStart(context.Context, string, container.ExecStartOptions) error {
	return nil
}

func (f *fakeEngine) ContainerExecInspect(_ context.Context, execID string) (container.ExecInspect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[f.execs[execID]]
	if c == nil {
		return container.ExecInspect{}, errdefs.ErrNotFound
	}
	code := 0
	if _, injected := f.fileInContainer(c, probePath); !injected || (f.probeOK != nil && !f.probeOK(c)) {
		code = 1
	}
	return container.ExecInspect{ExecID: execID, ContainerID: c.id, ExitCode: code}, nil
}

func (f *fakeEngine) ImagePull(_ context.Context, ref string, options image.PullOptions) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pullAuth[ref] = options.RegistryAuth
	if message, failing := f.pullErr[ref]; failing {
		return io.NopCloser(strings.NewReader(`{"status":"Pulling"}` + "\n" + `{"errorDetail":{"message":"` + message + `"},"error":"` + message + `"}`)), nil
	}
	f.pulled = append(f.pulled, ref)
	return io.NopCloser(strings.NewReader(`{"status":"Downloaded newer image"}`)), nil
}

func (f *fakeEngine) ImageList(_ context.Context, options image.ListOptions) ([]image.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ref := options.Filters.Get("reference")
	if len(ref) == 1 && slices.Contains(f.pulled, ref[0]) {
		return []image.Summary{{ID: ref[0]}}, nil
	}
	return nil, nil
}

func (f *fakeEngine) ImageInspect(_ context.Context, ref string, _ ...client.ImageInspectOption) (image.InspectResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failImageInspect {
		return image.InspectResponse{}, errdefs.ErrUnavailable.WithMessage("inspect failed")
	}
	if !f.holdsImage(ref) && !strings.HasPrefix(ref, "tools") {
		return image.InspectResponse{}, errdefs.ErrNotFound.WithMessage("no such image " + ref)
	}
	volumes := map[string]struct{}{}
	for _, target := range f.imageVolumes {
		volumes[target] = struct{}{}
	}
	return image.InspectResponse{ID: f.inspectedID(ref), Config: &dockerspec.DockerOCIImageConfig{ImageConfig: ocispec.ImageConfig{Volumes: volumes}}}, nil
}

func (f *fakeEngine) NetworkCreate(_ context.Context, name string, options network.CreateOptions) (network.CreateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.networks[name]; ok {
		return network.CreateResponse{}, errdefs.ErrConflict.WithMessage("network with name " + name + " already exists")
	}
	if options.Options[gatewayModeIPv4] == gatewayIsolated {
		if f.podman {
			return network.CreateResponse{}, errdefs.ErrInvalidArgument.WithMessage("netavark: unsupported bridge network option: " + gatewayModeIPv4)
		}
		if f.gatewayMode == "invalid" {
			return network.CreateResponse{}, errdefs.ErrInvalidArgument.WithMessage("invalid label")
		}
		if f.gatewayMode == "forbid" {
			return network.CreateResponse{}, errdefs.ErrPermissionDenied.WithMessage("refused by the engine proxy")
		}
		if f.gatewayMode == "refuse" {
			return network.CreateResponse{}, errdefs.ErrInvalidArgument.WithMessage("unknown gateway mode isolated")
		}
	}
	f.networks[name] = &fakeNetwork{options: options}
	f.record("network create %s", name)
	return network.CreateResponse{ID: name}, nil
}

func (f *fakeEngine) NetworkList(_ context.Context, _ network.ListOptions) ([]network.Summary, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	list := make([]network.Summary, 0, len(f.networks))
	for name, net := range f.networks {
		list = append(list, network.Summary{Name: name, Internal: net.options.Internal, Options: net.options.Options, Labels: net.options.Labels})
	}
	return list, nil
}

func (f *fakeEngine) NetworkInspect(_ context.Context, name string, _ network.InspectOptions) (network.Inspect, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.networkInspectErr != nil {
		return network.Inspect{}, f.networkInspectErr
	}
	net, ok := f.networks[name]
	if !ok {
		return network.Inspect{}, errdefs.ErrNotFound.WithMessage("network " + name + " not found")
	}
	members := map[string]network.EndpointResource{}
	// As the engines do: a stopped container stays configured on the network but is not listed.
	for _, id := range net.members {
		if member := f.containers[id]; member.state == "running" || member.state == "restarting" {
			members[id] = network.EndpointResource{Name: member.name}
		}
	}
	ipam := network.IPAM{Config: []network.IPAMConfig{{Subnet: "172.30.0.0/16", Gateway: "172.30.0.1"}}}
	if net.options.Options[gatewayModeIPv4] == gatewayIsolated && f.gatewayMode == "" {
		ipam.Config[0].Gateway = ""
	}
	return network.Inspect{Name: name, Internal: net.options.Internal, Options: net.options.Options, Labels: net.options.Labels,
		Containers: members, IPAM: ipam}, nil
}

func (f *fakeEngine) NetworkRemove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	net, ok := f.networks[name]
	if !ok {
		return errdefs.ErrNotFound
	}
	if f.removeErr != nil {
		return f.removeErr
	}
	if len(net.members) > 0 {
		return errdefs.ErrPermissionDenied.WithMessage("network has active endpoints")
	}
	delete(f.networks, name)
	f.record("network remove %s", name)
	return nil
}

func (f *fakeEngine) NetworkConnect(_ context.Context, name, ref string, settings *network.EndpointSettings) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	net, ok := f.networks[name]
	if !ok {
		return errdefs.ErrNotFound
	}
	c, err := f.find(ref)
	if err != nil {
		return err
	}
	if failure := f.connectErr[c.id]; failure != nil {
		return failure
	}
	if slices.Contains(net.members, c.id) {
		return errdefs.ErrPermissionDenied.WithMessage("endpoint with name " + c.name + " already exists in network " + name)
	}
	net.members = append(net.members, c.id)
	c.networks = append(c.networks, name)
	if settings != nil && len(settings.Aliases) > 0 {
		if c.aliases == nil {
			c.aliases = map[string][]string{}
		}
		c.aliases[name] = slices.Clone(settings.Aliases)
	}
	f.record("connect %s %s", name, c.name)
	return nil
}

func (f *fakeEngine) NetworkDisconnect(_ context.Context, name, ref string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	net, ok := f.networks[name]
	if !ok {
		return errdefs.ErrNotFound
	}
	c, err := f.find(ref)
	if err != nil {
		return err
	}
	net.members = slices.DeleteFunc(net.members, func(m string) bool { return m == c.id })
	c.networks = slices.DeleteFunc(c.networks, func(n string) bool { return n == name })
	delete(c.aliases, name)
	// A disconnect error is returned after the detach: the container being removed is already
	// stopped, so it holds no live connection to the network, as on a real engine.
	if failure := f.disconnectErr[c.id]; failure != nil {
		return failure
	}
	f.record("disconnect %s %s", name, c.name)
	return nil
}

func (f *fakeEngine) VolumeCreate(_ context.Context, options volume.CreateOptions) (volume.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.volumes[options.Name] = options.Labels
	if f.volumeOpts == nil {
		f.volumeOpts = map[string]map[string]string{}
	}
	f.volumeOpts[options.Name] = options.DriverOpts
	f.record("volume create %s", options.Name)
	return volume.Volume{Name: options.Name, Labels: options.Labels}, nil
}

func (f *fakeEngine) VolumeInspect(_ context.Context, name string) (volume.Volume, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	labels, ok := f.volumes[name]
	if !ok {
		return volume.Volume{}, errdefs.ErrNotFound.WithMessage("no such volume")
	}
	return volume.Volume{Name: name, Labels: labels, Options: f.volumeOpts[name]}, nil
}

func (f *fakeEngine) VolumeRemove(_ context.Context, name string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.volumes[name]; !ok {
		return errdefs.ErrNotFound
	}
	// The engine refuses to remove a volume a container still mounts.
	for _, c := range f.containers {
		for _, m := range volumeMounts(&c.host) {
			if m.Source == name {
				return errdefs.ErrConflict.WithMessage("volume is in use")
			}
		}
	}
	delete(f.volumes, name)
	delete(f.volumeFiles, name)
	f.record("volume remove %s", name)
	return nil
}

func (f *fakeEngine) VolumeList(_ context.Context, options volume.ListOptions) (volume.ListResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*volume.Volume
	for name, labels := range f.volumes {
		if matchesLabels(labels, options.Filters.Get("label")) {
			out = append(out, &volume.Volume{Name: name, Labels: labels})
		}
	}
	return volume.ListResponse{Volumes: out}, nil
}

// byName finds a container the runtime created.
func (f *fakeEngine) byName(name string) *fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, _ := f.find(name)
	return c
}

func (f *fakeEngine) appContainers(appID string) []*fakeContainer {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*fakeContainer
	for _, c := range f.containers {
		if c.config.Labels[labelApp] == appID && c.config.Labels[labelComponent] == componentApp {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *fakeContainer) int { return a.created.Compare(b.created) })
	return out
}

// fileInContainer is a file at path in the container's own layer or in a volume mounted into it.
func (f *fakeEngine) fileInContainer(c *fakeContainer, path string) ([]byte, bool) {
	if body, ok := c.files[path]; ok {
		return body, true
	}
	if m, ok := c.volumeMountAt(path); ok {
		body, found := f.volumeFiles[m.Source][path]
		return body, found
	}
	return nil, false
}

func (f *fakeEngine) fileBody(c *fakeContainer, path string) []byte {
	body, _ := f.fileInContainer(c, path)
	return body
}

// ownedVolumes are the volumes an app or project owns; the platform's shared probe volume is no one's.
func (f *fakeEngine) ownedVolumes() map[string]map[string]string {
	owned := map[string]map[string]string{}
	for name, labels := range f.volumes {
		if labels[engineproxy.SharedReadOnlyLabel] != "true" {
			owned[name] = labels
		}
	}
	return owned
}

// appContainers0 is every app container, for a test that changes one's state; the caller holds f.mu.
func (f *fakeEngine) appContainers0() []*fakeContainer {
	var out []*fakeContainer
	for _, c := range f.containers {
		if c.config.Labels[labelComponent] == componentApp {
			out = append(out, c)
		}
	}
	return out
}

// volumeMounts is every volume a container mounts, as the engine reports it: Mounts, and Binds
// whose source is a named volume ("name:/target[:options]").
func volumeMounts(host *container.HostConfig) []mount.Mount {
	mounts := slices.Clone(host.Mounts)
	for _, bind := range host.Binds {
		parts := strings.SplitN(bind, ":", 3)
		if len(parts) >= 2 {
			mounts = append(mounts, mount.Mount{Type: mount.TypeVolume, Source: parts[0], Target: parts[1]})
		}
	}
	return mounts
}

// volumeSummary is the volume as a list answers it.
func (f *fakeEngine) volumeSummary(name string) volume.Volume {
	f.mu.Lock()
	defer f.mu.Unlock()
	return volume.Volume{Name: name, Labels: f.volumes[name], Options: f.volumeOpts[name]}
}
