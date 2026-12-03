package provisioner

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
)

// preRecreateInfix names the container set aside while its replacement takes its name; the engine proxy admits
// the rename and the volumes-from of exactly this shape (engineproxy.CheckRename, checkVolumesFrom).
const preRecreateInfix = "-pre-recreate-"

// anonymousVolume is the name Docker gives a volume made by an image's VOLUME line.
var anonymousVolume = regexp.MustCompile(`^[0-9a-f]{64}$`)

// RecreateWithoutNetRaw replaces a tenant container that holds NET_RAW by one that does not, on the same data.
// The sequence keeps the old container until the new one answers: stop it, set it aside under another name, create
// the replacement from its settings with NET_RAW dropped (the old one's volumes handed over, so no data is copied),
// start it if the old one ran, wait until it is ready, and only then remove the old one without its volumes.
// Containers that run in its network namespace (the DocumentDB gateway) are replaced the same way, after it.
// Any failure puts everything back as it was and says so; a container that was stopped stays stopped.
func (r *RealDockerClient) RecreateWithoutNetRaw(ctx context.Context, name string) error {
	all, err := r.managedContainers(ctx)
	if err != nil {
		return err
	}
	var target *container.InspectResponse
	for index := range all {
		if containerName(all[index]) == name {
			target = &all[index]
		}
	}
	switch {
	case isSetAside(name):
		return fmt.Errorf("%s is a container set aside by an earlier upgrade or recreate, not a database to recreate", name)
	case target == nil:
		return fmt.Errorf("no managed container named %s", name)
	case !holdsNetRaw(target.HostConfig):
		return nil
	case !r.onTenants(*target, all):
		return fmt.Errorf("%s is not on the tenants network", name)
	}
	run := recreation{r: r, runID: strconv.FormatInt(time.Now().UnixNano(), 36)}
	chain := []container.InspectResponse{*target}
	for _, one := range all {
		if one.ID != target.ID && (joinsNetnsOf(one.HostConfig) == target.ID || joinsNetnsOf(one.HostConfig) == name) {
			chain = append(chain, one)
		}
	}
	return run.replaceAll(ctx, chain)
}

// recreation is one replacement in progress, with what it takes to undo it.
type recreation struct {
	r     *RealDockerClient
	runID string
	undo  []func(context.Context) error
	// parked are the old containers, removed once everything runs.
	parked []string
	// wasRunning are the old containers to start again on a rollback, in the order they ran.
	wasRunning []string
}

func (run *recreation) replaceAll(ctx context.Context, chain []container.InspectResponse) (err error) {
	defer func() {
		if err == nil {
			return
		}
		err = run.rollback(ctx, err)
	}()
	for _, old := range chain {
		if old.State != nil && old.State.Running {
			run.wasRunning = append(run.wasRunning, containerName(old))
		}
	}
	// Dependents first on the way down, the database last, so nothing writes while the data is handed over.
	for index := len(chain) - 1; index >= 0; index-- {
		if err := run.r.StopContainer(ctx, containerName(chain[index])); err != nil {
			return err
		}
	}
	for _, old := range chain {
		if err := run.replace(ctx, old, chain[0]); err != nil {
			return err
		}
	}
	// Everything runs: from here the old containers are leftovers, and a rollback would put back what is not needed.
	run.undo, run.wasRunning = nil, nil
	for _, parked := range run.parked {
		if err := run.r.removeKeepingVolumes(ctx, parked); err != nil {
			return fmt.Errorf("the replacement runs, but the old container %s could not be removed: %w", parked, err)
		}
	}
	return nil
}

// replace sets one container aside and creates, starts and checks its replacement.
func (run *recreation) replace(ctx context.Context, old, head container.InspectResponse) error {
	name := containerName(old)
	parked := name + preRecreateInfix + run.runID
	spec, err := run.replacementSpec(ctx, old, head, parked)
	if err != nil {
		return err
	}
	if err := run.r.RenameContainer(ctx, old.ID, parked); err != nil {
		return err
	}
	run.undo = append(run.undo, func(ctx context.Context) error { return run.r.RenameContainer(ctx, old.ID, name) })
	run.parked = append(run.parked, parked)
	id, err := run.r.CreateContainerSpec(ctx, spec)
	if err != nil {
		return fmt.Errorf("create the replacement of %s: %w", name, err)
	}
	run.undo = append(run.undo, func(ctx context.Context) error { return run.r.removeKeepingVolumes(ctx, id) })
	if err := run.prepare(ctx, old, id); err != nil {
		return err
	}
	if old.State == nil || !old.State.Running {
		return nil
	}
	if err := run.r.StartContainer(ctx, id); err != nil {
		return err
	}
	return run.r.ready(ctx, id, name, joinsNetnsOf(old.HostConfig) != "")
}

// replacementSpec is the old container's settings, minus NET_RAW, running in the namespace of the replacement head.
func (run *recreation) replacementSpec(ctx context.Context, old, head container.InspectResponse, parked string) (ContainerSpec, error) {
	spec, err := run.r.specFromInspect(old, parked)
	if err != nil {
		return ContainerSpec{}, err
	}
	shared := joinsNetnsOf(old.HostConfig)
	if shared == "" {
		return spec, nil
	}
	spec.NetnsOf = containerName(head)
	if joinsNetnsOf(head.HostConfig) != "" {
		// Recreated alone: the container it runs in is not being replaced, so its own name will do.
		named, err := run.r.inspectContainer(ctx, shared)
		if err != nil {
			return ContainerSpec{}, err
		}
		spec.NetnsOf = containerName(named)
	}
	return spec, nil
}

// prepare gives the created replacement what the old one held outside its volumes, and its other networks.
func (run *recreation) prepare(ctx context.Context, old container.InspectResponse, id string) error {
	name := containerName(old)
	if err := run.r.carryOverFiles(ctx, old.ID, id); err != nil {
		return fmt.Errorf("carry over the files of %s: %w", name, err)
	}
	for _, other := range otherNetworks(old, run.r.netName) {
		if err := run.r.c.NetworkConnect(ctx, other, id, nil); err != nil && !alreadyConnected(err) {
			return fmt.Errorf("join %s to %s: %w", name, other, err)
		}
	}
	return nil
}

// isSetAside says whether a name is one a recreate or a major upgrade gave a container it replaced.
func isSetAside(name string) bool {
	return strings.Contains(name, preRecreateInfix) || strings.Contains(name, "-pre-upgrade-")
}

// carriedPaths are what a container keeps outside its volumes and a replacement must have again: the WAL archive
// directory, whose segments the platform has not shipped yet, and the DocumentDB gateway's certificate. The second
// element is where the archive is extracted: the parent of the path.
var carriedPaths = [][2]string{
	{WALArchiveDir, "/"},
	{documentDBGatewayTLSDir, documentDBGatewayHome},
}

// carryOverFiles copies carriedPaths that the old container has into the new one, before it starts.
func (r *RealDockerClient) carryOverFiles(ctx context.Context, oldID, newID string) error {
	for _, carried := range carriedPaths {
		body, _, err := r.c.CopyFromContainer(ctx, oldID, carried[0])
		if errdefs.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", carried[0], err)
		}
		copyErr := r.CopyToContainer(ctx, newID, carried[1], body)
		_ = body.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return nil
}

// rollback undoes what was done, newest first, and starts what ran before; the error says whether that worked too.
func (run *recreation) rollback(ctx context.Context, cause error) error {
	// The caller's context may be the reason for the failure.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	var problems []error
	for index := len(run.undo) - 1; index >= 0; index-- {
		if err := run.undo[index](ctx); err != nil {
			problems = append(problems, err)
		}
	}
	for _, name := range run.wasRunning {
		if err := run.r.StartContainer(ctx, name); err != nil {
			problems = append(problems, fmt.Errorf("start %s again: %w", name, err))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("recreate failed (%w) and putting it back failed too: %w", cause, errors.Join(problems...))
	}
	return fmt.Errorf("recreate failed and was undone, the containers are as they were: %w", cause)
}

// removeKeepingVolumes removes a container but leaves its volumes: the replacement uses them.
func (r *RealDockerClient) removeKeepingVolumes(ctx context.Context, id string) error {
	err := r.c.ContainerRemove(ctx, id, container.RemoveOptions{Force: true, RemoveVolumes: false})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove container %s: %w", id, err)
	}
	return nil
}

func alreadyConnected(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "already exists") || strings.Contains(message, "already connected") || strings.Contains(message, "already attached")
}

// otherNetworks are the networks a container is on besides the tenants network (a project's own, once an app is there).
func otherNetworks(old container.InspectResponse, tenants string) []string {
	var others []string
	if old.NetworkSettings == nil {
		return nil
	}
	for name := range old.NetworkSettings.Networks {
		if name != tenants && name != "bridge" && name != "none" && name != "host" {
			others = append(others, name)
		}
	}
	return others
}

// specFromInspect is what provisioning would create for this container, minus NET_RAW. A container with anything
// this does not carry over (a bind mount, several named volumes) is refused rather than recreated differently.
func (r *RealDockerClient) specFromInspect(old container.InspectResponse, parked string) (ContainerSpec, error) {
	if old.Config == nil || old.HostConfig == nil {
		return ContainerSpec{}, fmt.Errorf("%s has no configuration to read", containerName(old))
	}
	spec := ContainerSpec{
		Name:       containerName(old),
		Image:      old.Config.Image,
		Env:        envMap(old.Config.Env),
		Entrypoint: old.Config.Entrypoint,
		Cmd:        old.Config.Cmd,
		Limits:     ContainerLimits{MemoryBytes: old.HostConfig.Memory, NanoCPUs: old.HostConfig.NanoCPUs},
		StopSignal: old.Config.StopSignal,
		User:       old.Config.User,
		Project:    old.Config.Labels[projectLabel],
	}
	if len(old.HostConfig.Binds) > 0 {
		return ContainerSpec{}, fmt.Errorf("%s has a bind mount; recreating it by hand is safer", spec.Name)
	}
	ports, err := publishedPorts(old.HostConfig, old.NetworkSettings)
	if err != nil {
		return ContainerSpec{}, fmt.Errorf("%s: %w", spec.Name, err)
	}
	spec.Ports = ports
	named := 0
	for _, mounted := range old.Mounts {
		switch {
		case mounted.Type != "volume":
			return ContainerSpec{}, fmt.Errorf("%s has a %s mount; recreating it by hand is safer", spec.Name, mounted.Type)
		case anonymousVolume.MatchString(mounted.Name):
			spec.VolumesFrom = parked
		default:
			named++
			spec.DataVolume, spec.DataVolumeName = mounted.Destination, mounted.Name
		}
	}
	if named > 1 {
		return ContainerSpec{}, fmt.Errorf("%s has %d named volumes; recreating it by hand is safer", spec.Name, named)
	}
	return spec, nil
}

func envMap(list []string) map[string]string {
	env := make(map[string]string, len(list))
	for _, entry := range list {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	return env
}

// publishedPorts maps each published tcp port of the container to the host port it holds, so the replacement keeps
// it. A binding that left the choice to the engine keeps the port the engine chose while the container ran.
func publishedPorts(host *container.HostConfig, settings *container.NetworkSettings) (map[string]string, error) {
	ports := map[string]string{}
	for port, bindings := range host.PortBindings {
		if port.Proto() != "tcp" || len(bindings) != 1 {
			return nil, fmt.Errorf("port %s is published in a way a recreate does not carry over", port)
		}
		hostPort := bindings[0].HostPort
		if hostPort == "" && settings != nil && len(settings.Ports[port]) > 0 {
			hostPort = settings.Ports[port][0].HostPort
		}
		ports[port.Port()] = hostPort
	}
	return ports, nil
}

// readyOverride lets a test decide when a replacement counts as up.
var readyOverride func(ctx context.Context, id, name string) error

// ready waits until the replacement serves: running and healthy, and for a Postgres container answering pg_isready.
func (r *RealDockerClient) ready(ctx context.Context, id, name string, sharesNetns bool) error {
	if readyOverride != nil {
		return readyOverride(ctx, id, name)
	}
	if err := r.WaitForHealthy(ctx, id); err != nil {
		return err
	}
	if sharesNetns {
		return waitForGateway(ctx, r, id)
	}
	if !strings.HasSuffix(name, "-postgres") {
		return nil
	}
	deadline := time.Now().Add(postgresReadyTimeout * 2)
	for time.Now().Before(deadline) {
		if code, err := r.ExecInContainer(ctx, id, []string{"pg_isready", "-U", defaultPostgresSuperuser}); err == nil && code == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("%s did not answer pg_isready", name)
}
