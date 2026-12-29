package dockerapps

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/api/types/volume"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/imageref"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ErrNoFunctionSandbox: the engine cannot run the function runtime under gVisor. Tenant code never
// runs on the host kernel, so nothing is created without it and there is no opt-out.
var ErrNoFunctionSandbox = errors.New("the function sandbox is not available")

const (
	componentFunctionRuntime = engineproxy.ComponentFunctionRuntime
	labelFunctionConfig      = "excalibase.function-config"
	functionRuntimeUser      = "1000:1000"
	functionRuntimePort      = 8000
	// The secret is a file in a volume only the runtime mounts, read-only (EXC-965). The image reads the
	// one path it is granted, and function code reaches neither the file nor an environment that has no secret.
	componentFunctionFiller = "function-secret-fill"
	functionSecretDir       = "/run/secrets"
	functionSecretName      = "runtime-secret"
	functionSecretFile      = functionSecretDir + "/" + functionSecretName
	functionSecretMode      = 0o400
	functionUID             = 1000
	functionPidsLimit       = int64(256)
	gvisorRuntime           = "runsc"
	noNewPrivileges         = "no-new-privileges"
)

// FunctionRuntimeOptions are the operator's settings for per-project function runtimes.
type FunctionRuntimeOptions struct {
	// Sandbox is the OCI runtime tenant code runs under; it must be gVisor (runsc).
	Sandbox string
	// Provisioning is the container that calls the runtime; it joins each runtime's network.
	Provisioning string
}

// FunctionRuntime keeps each project's function runtime as one container on its own network, the
// single-host counterpart of the cluster's per-project Deployment (EXC-965).
//
// It rides on the apps' runtime: the engine, the network prefix and how project networks are
// fenced (isolated gateway, no route off the host unless the operator gave apps egress) are the same.
type FunctionRuntime struct {
	apps   *Runtime
	engine Engine
	opts   FunctionRuntimeOptions
	// scopes serialises the changes to one project's runtime: remaking its network must not interleave with another Ensure.
	scopes sync.Map
}

func NewFunctionRuntime(apps *Runtime, opts FunctionRuntimeOptions) (*FunctionRuntime, error) {
	if apps == nil {
		return nil, errors.New("function runtimes on a single host need the app runtime's engine")
	}
	if opts.Provisioning == "" {
		return nil, errors.New("function runtimes need provisioning's container name")
	}
	runtime := &FunctionRuntime{apps: apps, engine: apps.engine, opts: opts}
	apps.functions = runtime
	return runtime, nil
}

func functionContainerName(scope string) string { return managedPrefix + "fn-" + shortHash(scope, 12) }

func (f *FunctionRuntime) networkName(scope string) string {
	return f.apps.opts.NetworkPrefix + "fn-" + shortHash(scope, 12)
}

// URL is where provisioning reaches the runtime: its name on the runtime's own network.
func (f *FunctionRuntime) URL(scope string) string {
	return "http://" + functionContainerName(scope) + ":" + strconv.Itoa(functionRuntimePort) //NOSONAR the runtime's name on its own internal network, where no certificate can be issued
}

// RequireSandbox is asked on every request, so a gVisor that goes away is noticed at once.
func (f *FunctionRuntime) RequireSandbox(ctx context.Context) error {
	if f.opts.Sandbox != gvisorRuntime {
		return fmt.Errorf("%w: the sandbox runtime is %q, want %s", ErrNoFunctionSandbox, f.opts.Sandbox, gvisorRuntime)
	}
	info, err := f.engine.Info(ctx)
	if err != nil {
		return fmt.Errorf("%w: the engine's runtimes cannot be read: %v", ErrNoFunctionSandbox, err)
	}
	if _, ok := info.Runtimes[f.opts.Sandbox]; !ok {
		return fmt.Errorf("%w: the engine has no %s runtime", ErrNoFunctionSandbox, f.opts.Sandbox)
	}
	return nil
}

func (f *FunctionRuntime) Exists(ctx context.Context, scope string) (bool, error) {
	_, err := f.engine.ContainerInspect(ctx, functionContainerName(scope))
	if errdefs.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (f *FunctionRuntime) Rollout(ctx context.Context, scope string) (k8s.DenoRolloutState, error) {
	inspect, err := f.engine.ContainerInspect(ctx, functionContainerName(scope))
	if errdefs.IsNotFound(err) {
		return k8s.DenoRuntimeAbsent, nil
	}
	if err != nil {
		return k8s.DenoRuntimeAbsent, fmt.Errorf("read the function runtime: %w", err)
	}
	if inspect.State.Running && !inspect.State.Restarting {
		return k8s.DenoRuntimeReady, nil
	}
	return k8s.DenoRuntimeRollingOut, nil
}

// ApplyCap brings a live runtime to the plan's cap and says whether it changed. A container's labels
// cannot change while it lives, so a new cap replaces the runtime with the same configuration, as the
// cluster's pod rolls for its bandwidth annotation. A runtime that does not exist is left alone.
func (f *FunctionRuntime) ApplyCap(ctx context.Context, scope string, bitsPerSecond int64) (bool, error) {
	unlock := f.lockScope(scope)
	defer unlock()
	current, err := f.engine.ContainerInspect(ctx, functionContainerName(scope))
	if errdefs.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the function runtime: %w", err)
	}
	if egressBitsOf(current.Config.Labels) == bitsPerSecond {
		return false, nil
	}
	if err := f.requireLimiter(bitsPerSecond); err != nil {
		return false, err
	}
	return true, f.recap(ctx, scope, current, bitsPerSecond, current.State != nil && current.State.Running)
}

// recap replaces the runtime by one built the way create builds it, from the image, environment,
// labels and limits the old one carries, with the new cap. It is started when run is set; otherwise it
// is made with no restart policy so a daemon restart does not bring a suspended runtime back, and start
// gives it the policy. What was deployed to it is lost. The inspected body is never reused: it holds
// fields the engine proxy refuses.
func (f *FunctionRuntime) recap(ctx context.Context, scope string, current container.InspectResponse, bitsPerSecond int64, run bool) error {
	if current.Config == nil || current.HostConfig == nil || current.ContainerJSONBase == nil {
		return errors.New("read the function runtime: the engine answered no configuration")
	}
	labels := maps.Clone(current.Config.Labels)
	delete(labels, labelEgressBPS)
	if bitsPerSecond > 0 {
		labels[labelEgressBPS] = strconv.FormatInt(bitsPerSecond, 10)
	}
	restart := container.RestartPolicyUnlessStopped
	if !run {
		restart = container.RestartPolicyDisabled
	}
	env, err := f.secretToFile(ctx, scope, labels, current.Config.Env)
	if err != nil {
		return err
	}
	if err := f.engine.ContainerRemove(ctx, current.ID, container.RemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("replace the function runtime: %w", err)
	}
	created, err := f.createBody(ctx, scope, runtimeBody{image: current.Config.Image, env: env, labels: labels,
		memory: current.HostConfig.Memory, nanoCPUs: current.HostConfig.NanoCPUs, restart: restart,
		secretVolume: f.secretVolumeName(scope)})
	if err != nil || !run {
		return err
	}
	return f.startCapped(ctx, created)
}

// secretToFile carries a runtime made when the secret was in its environment over to the file: the volume
// is made from that secret, the owner label is set and the environment loses the secret. A runtime that
// already has its volume is left as it is. This runs before the old runtime is removed, so a failure
// leaves it.
func (f *FunctionRuntime) secretToFile(ctx context.Context, scope string, labels map[string]string, env []string) ([]string, error) {
	if labels[engineproxy.FunctionOwnerLabel] != "" {
		return env, nil
	}
	var secret string
	moved := make([]string, 0, len(env)+1)
	for _, entry := range env {
		switch name, value, _ := strings.Cut(entry, "="); name {
		case "RUNTIME_SECRET":
			secret = value
		case "RUNTIME_SECRET_FROM_ENV":
		default:
			moved = append(moved, entry)
		}
	}
	if secret == "" {
		return nil, errors.New("replace the function runtime: it carries no secret to move into a file")
	}
	if _, err := f.makeSecretVolume(ctx, scope, secret); err != nil {
		return nil, err
	}
	labels[engineproxy.FunctionOwnerLabel] = functionOwner(scope)
	return append(moved, "RUNTIME_SECRET_FILE="+functionSecretFile), nil
}

// Ensure brings the project's runtime to the spec: it creates it, or replaces it when its
// image, secret, allowlist or limits differ. A replaced runtime loses what was deployed to it.
func (f *FunctionRuntime) Ensure(ctx context.Context, scope string, spec k8s.DenoRuntimeSpec) error {
	if err := f.RequireSandbox(ctx); err != nil {
		return err
	}
	if spec.RuntimeSecret == "" {
		return errors.New("a function runtime needs its secret")
	}
	if err := f.requireLimiter(spec.EgressBitsPerSecond); err != nil {
		return err
	}
	if err := imageref.RequirePinned(spec.Image); err != nil {
		return fmt.Errorf("function runtime image: %w", err)
	}
	want := f.wantNetwork(spec)
	if err := f.requirePortFence(want); err != nil {
		return err
	}
	// Before the lock: a pull takes minutes, and a suspension must not wait on it.
	if err := f.ensureImage(ctx, spec.Image); err != nil {
		return err
	}
	unlock := f.lockScope(scope)
	defer unlock()
	// Every time: provisioning's attachment is lost when its container is recreated, and an
	// unchanged runtime must not leave it unreachable.
	if err := f.ensureNetwork(ctx, scope, want); err != nil {
		return err
	}
	name, config := functionContainerName(scope), functionConfigHash(spec)
	current, err := f.engine.ContainerInspect(ctx, name)
	switch {
	case err == nil && current.Config.Labels[labelFunctionConfig] == config && current.State.Running && hasTierMemory(current, spec.Tier):
		if egressBitsOf(current.Config.Labels) == spec.EgressBitsPerSecond {
			return nil
		}
		return f.recap(ctx, scope, current, spec.EgressBitsPerSecond, true)
	case err == nil:
		if err := f.engine.ContainerRemove(ctx, current.ID, container.RemoveOptions{Force: true}); err != nil {
			return fmt.Errorf("replace the function runtime: %w", err)
		}
	case !errdefs.IsNotFound(err):
		return fmt.Errorf("read the function runtime: %w", err)
	}
	return f.create(ctx, scope, spec, config)
}

// requireLimiter fails closed: a runtime that must be capped where nothing can cap it must not run.
func (f *FunctionRuntime) requireLimiter(bitsPerSecond int64) error {
	if bitsPerSecond > 0 && f.apps.opts.EgressLimiterImage == "" {
		return ErrEgressLimiterUnavailable
	}
	return nil
}

func (f *FunctionRuntime) create(ctx context.Context, scope string, spec k8s.DenoRuntimeSpec, config string) error {
	if err := f.ensureImage(ctx, spec.Image); err != nil {
		return err
	}
	nanoCPUs, memory := k8s.DenoTierLimits(spec.Tier)
	secretVolume, err := f.makeSecretVolume(ctx, scope, spec.RuntimeSecret)
	if err != nil {
		return err
	}
	labels := map[string]string{labelManaged: "true", labelComponent: componentFunctionRuntime, labelFunctionConfig: config,
		engineproxy.FunctionOwnerLabel: functionOwner(scope)}
	if spec.EgressBitsPerSecond > 0 {
		labels[labelEgressBPS] = strconv.FormatInt(spec.EgressBitsPerSecond, 10)
	}
	created, err := f.createBody(ctx, scope, runtimeBody{image: spec.Image, env: functionEnv(spec, memory), labels: labels,
		memory: memory, nanoCPUs: nanoCPUs, restart: container.RestartPolicyUnlessStopped, secretVolume: secretVolume})
	if err != nil {
		return err
	}
	return f.startCapped(ctx, created)
}

// hasTierMemory says whether the runtime runs under the memory limit its plan has now. A limit that changed with
// a release is in no label, so it is read from the container (EXC-1318).
func hasTierMemory(current container.InspectResponse, tier string) bool {
	_, memory := k8s.DenoTierLimits(tier)
	return current.HostConfig != nil && current.HostConfig.Memory == memory
}

// runtimeBody is what differs between one runtime and the next; the rest of the body is fixed.
type runtimeBody struct {
	image            string
	env              []string
	labels           map[string]string
	memory, nanoCPUs int64
	restart          container.RestartPolicyMode
	secretVolume     string
}

// createBody makes the runtime's container, never started, and returns its id. The body is the one
// the engine proxy admits: create and recap both build it here.
func (f *FunctionRuntime) createBody(ctx context.Context, scope string, body runtimeBody) (string, error) {
	pids := functionPidsLimit
	netName := f.networkName(scope)
	created, err := f.engine.ContainerCreate(ctx, &container.Config{
		Image: body.image, User: functionRuntimeUser, Env: body.env, Labels: body.labels,
	}, &container.HostConfig{
		NetworkMode: container.NetworkMode(netName), Runtime: f.opts.Sandbox,
		CapDrop: []string{"ALL"}, SecurityOpt: []string{noNewPrivileges}, RestartPolicy: container.RestartPolicy{Name: body.restart},
		Mounts:    []mount.Mount{{Type: mount.TypeVolume, Source: body.secretVolume, Target: functionSecretDir, ReadOnly: true, VolumeOptions: &mount.VolumeOptions{NoCopy: true}}},
		Resources: container.Resources{Memory: body.memory, MemorySwap: body.memory, NanoCPUs: body.nanoCPUs, PidsLimit: &pids},
	}, &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{netName: {}}}, nil, functionContainerName(scope))
	if err != nil {
		return "", errors.Join(fmt.Errorf("create the function runtime: %w", err), f.removeSecretVolume(ctx, scope))
	}
	return created.ID, nil
}

// startCapped starts the runtime and sets the plan's cap on it, which its label carries. One that
// cannot be capped is stopped: it must not serve without its limit.
func (f *FunctionRuntime) startCapped(ctx context.Context, id string) error {
	if err := f.engine.ContainerStart(ctx, id, container.StartOptions{}); err != nil {
		return fmt.Errorf("start the function runtime: %w", err)
	}
	return f.apps.shapeStarted(ctx, []string{id})
}

func (f *FunctionRuntime) ensureImage(ctx context.Context, ref string) error {
	if _, err := f.engine.ImageInspect(ctx, ref); err == nil {
		return nil
	} else if !errdefs.IsNotFound(err) {
		return fmt.Errorf("read the function runtime image: %w", err)
	}
	return pullToEnd(ctx, f.engine, ref, "")
}

// stop halts the runtime, as a suspension or a scheduled deletion does; a runtime never made is fine.
func (f *FunctionRuntime) stop(ctx context.Context, scope string) error {
	unlock := f.lockScope(scope)
	defer unlock()
	timeout := appStopSeconds
	err := f.engine.ContainerStop(ctx, functionContainerName(scope), container.StopOptions{Timeout: &timeout})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("stop the function runtime: %w", err)
	}
	return nil
}

// start brings back a runtime stop halted; a runtime never made is fine.
func (f *FunctionRuntime) start(ctx context.Context, scope string) error {
	unlock := f.lockScope(scope)
	defer unlock()
	name := functionContainerName(scope)
	current, err := f.engine.ContainerInspect(ctx, name)
	if errdefs.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the function runtime: %w", err)
	}
	if current.HostConfig != nil && current.HostConfig.RestartPolicy.Name == container.RestartPolicyDisabled {
		return f.recap(ctx, scope, current, egressBitsOf(current.Config.Labels), true)
	}
	return f.startCapped(ctx, name)
}

// remove deletes the runtime and its network when its project is deleted.
func (f *FunctionRuntime) remove(ctx context.Context, scope string) error {
	unlock := f.lockScope(scope)
	defer unlock()
	return f.removeRuntime(ctx, scope)
}

// removeRuntime is remove for a caller that already holds the project's lock.
func (f *FunctionRuntime) removeRuntime(ctx context.Context, scope string) error {
	name := functionContainerName(scope)
	if err := f.engine.ContainerRemove(ctx, name, container.RemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove the function runtime: %w", err)
	}
	netName := f.networkName(scope)
	if err := f.engine.NetworkDisconnect(ctx, netName, f.opts.Provisioning, true); err != nil && !notMember(err) {
		return fmt.Errorf("take provisioning off the function runtime's network: %w", err)
	}
	if err := f.engine.NetworkRemove(ctx, netName); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove the function runtime's network: %w", err)
	}
	return f.removeSecretVolume(ctx, scope)
}

// wantInternal: the runtime has a route off the host only when the operator gave apps egress AND the
// project has an allowlist, as the cluster opens its internet rule for a project with one alone
// (platform hosts are reached through the edge, not the internet).
func (f *FunctionRuntime) wantInternal(spec k8s.DenoRuntimeSpec) bool {
	return !f.apps.opts.Egress || len(spec.AllowedHosts) == 0
}

func (f *FunctionRuntime) lockScope(scope string) func() {
	lock, _ := f.scopes.LoadOrStore(scope, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

// ensureNetwork makes the runtime's own network and puts provisioning on it. An engine cannot change
// a network's options, so one that differs from the wanted (a project that gained or lost its allowlist,
// or a port; a bridge an older release named) is remade, with the runtime that was on it.
func (f *FunctionRuntime) ensureNetwork(ctx context.Context, scope string, want functionNetwork) error {
	name := f.networkName(scope)
	options := f.functionNetworkOptions(name, want)
	found, err := f.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	switch {
	case err == nil && !sameFunctionNetwork(found, options):
		if err := f.removeRuntime(ctx, scope); err != nil {
			return fmt.Errorf("remake the function runtime's network: %w", err)
		}
	case err != nil && !errdefs.IsNotFound(err):
		return fmt.Errorf("read the function runtime's network: %w", err)
	}
	if _, err := f.engine.NetworkCreate(ctx, name, options); err != nil && !errdefs.IsConflict(err) {
		return fmt.Errorf("create the function runtime's network: %w", err)
	}
	if err := f.engine.NetworkConnect(ctx, name, f.opts.Provisioning, nil); err != nil && !alreadyMember(err) {
		return fmt.Errorf("attach provisioning to the function runtime's network: %w", err)
	}
	return nil
}

func functionEnv(spec k8s.DenoRuntimeSpec, memoryBytes int64) []string {
	env := []string{
		"RUNTIME_SECRET_FILE=" + functionSecretFile,
		"ALLOWED_HOSTS=" + edgefn.EgressEnvValue(edgefn.MergeEgressHosts(spec.AllowedHosts, spec.PlatformHosts)),
		"EXCALIBASE_FUNCTIONS_V2=1",
		"EXCALIBASE_MEMORY_LIMIT_BYTES=" + strconv.FormatInt(memoryBytes, 10),
		"TMPDIR=/nonexistent",
	}
	if spec.ProvisioningURL != "" {
		env = append(env, "EXCALIBASE_PROVISIONING_URL="+spec.ProvisioningURL)
	}
	return env
}

// functionConfigHash names everything a running runtime must match; a different one replaces it.
func functionConfigHash(spec k8s.DenoRuntimeSpec) string {
	// "file" marks the secret as a file: a runtime made when it was in the environment is replaced.
	sum := sha256.Sum256([]byte(fmt.Sprint("file|", spec.Image, "|", spec.RuntimeSecret, "|", spec.Tier, "|", spec.ProvisioningURL, "|",
		edgefn.EgressEnvValue(edgefn.MergeEgressHosts(spec.AllowedHosts, spec.PlatformHosts)))))
	return hex.EncodeToString(sum[:8])
}

// functionOwner names the runtime a secret volume belongs to, on the volume and on the containers that mount it.
func functionOwner(scope string) string { return "fn-" + shortHash(scope, 12) }

func (f *FunctionRuntime) secretVolumeName(scope string) string {
	return f.apps.volumeName("fnsecret-" + shortHash(scope, 12))
}

// removeSecretVolume removes the volume after the filler a crash or a failed removal may have left: a
// volume in use cannot be removed, and would block the project's next start and its deletion.
func (f *FunctionRuntime) removeSecretVolume(ctx context.Context, scope string) error {
	if err := f.engine.ContainerRemove(ctx, f.secretVolumeName(scope)+"-fill", container.RemoveOptions{Force: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove the secret volume's leftover filler: %w", err)
	}
	if err := f.engine.VolumeRemove(ctx, f.secretVolumeName(scope), false); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove the function runtime's secret volume: %w", err)
	}
	return nil
}

// makeSecretVolume makes the runtime's volume afresh and writes the secret in through a container of the
// platform's tools image that is created and never started (the proxy refuses to start it). A volume the
// last runtime left is removed first, so the file is always the current secret and nothing is left over.
func (f *FunctionRuntime) makeSecretVolume(ctx context.Context, scope, secret string) (string, error) {
	if f.apps.opts.ToolsImage == "" {
		return "", errors.New("function runtimes need the disk tools image to write their secret (APP_DISK_TOOLS_IMAGE)")
	}
	if err := f.removeSecretVolume(ctx, scope); err != nil {
		return "", err
	}
	name, owner := f.secretVolumeName(scope), functionOwner(scope)
	if _, err := f.engine.VolumeCreate(ctx, volume.CreateOptions{Name: name, Labels: map[string]string{labelManaged: "true", engineproxy.FunctionOwnerLabel: owner}}); err != nil {
		return "", fmt.Errorf("create the function runtime's secret volume: %w", err)
	}
	if err := f.fillSecretVolume(ctx, scope, name, owner, secret); err != nil {
		return "", errors.Join(err, f.removeSecretVolume(ctx, scope))
	}
	return name, nil
}

func (f *FunctionRuntime) fillSecretVolume(ctx context.Context, scope, name, owner, secret string) error {
	filler := f.secretVolumeName(scope) + "-fill"
	created, err := f.engine.ContainerCreate(ctx, &container.Config{Image: f.apps.opts.ToolsImage, Labels: map[string]string{
		labelManaged: "true", labelComponent: componentFunctionFiller, engineproxy.SharedFillLabel: "true", engineproxy.FunctionOwnerLabel: owner,
	}}, &container.HostConfig{
		NetworkMode: "none", Runtime: f.opts.Sandbox, ReadonlyRootfs: true,
		Mounts: []mount.Mount{{Type: mount.TypeVolume, Source: name, Target: functionSecretDir, VolumeOptions: &mount.VolumeOptions{NoCopy: true}}},
	}, &network.NetworkingConfig{}, nil, filler)
	if err != nil {
		return fmt.Errorf("create the secret volume's filler: %w", err)
	}
	copyErr := f.copySecret(ctx, created.ID, secret)
	removeErr := f.engine.ContainerRemove(ctx, created.ID, container.RemoveOptions{Force: true})
	return errors.Join(copyErr, removeErr)
}

// copySecret writes the one file, readable by the runtime's user alone.
func (f *FunctionRuntime) copySecret(ctx context.Context, id, secret string) error {
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	header := tar.Header{Name: functionSecretName, Mode: functionSecretMode, Uid: functionUID, Gid: functionUID, Typeflag: tar.TypeReg, Size: int64(len(secret))}
	if err := writer.WriteHeader(&header); err != nil {
		return packErr(err)
	}
	if _, err := writer.Write([]byte(secret)); err != nil {
		return packErr(err)
	}
	if err := writer.Close(); err != nil {
		return packErr(err)
	}
	if err := f.engine.CopyToContainer(ctx, id, functionSecretDir, &archive, container.CopyToContainerOptions{}); err != nil {
		return fmt.Errorf("write the function runtime's secret: %w", err)
	}
	return nil
}

func packErr(err error) error { return fmt.Errorf("pack the function runtime's secret: %w", err) }
