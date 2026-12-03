package dockerapps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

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
	functionPidsLimit        = int64(256)
	gvisorRuntime            = "runsc"
	noNewPrivileges          = "no-new-privileges"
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

// ApplyCap changes nothing: a single host has no bandwidth cap for function runtimes yet, and the
// answer says so rather than claiming a cap that is not there.
func (f *FunctionRuntime) ApplyCap(context.Context, string, int64) (bool, error) { return false, nil }

// Ensure brings the project's runtime to the spec: it creates it, or replaces it when its
// image, secret, allowlist or limits differ. A replaced runtime loses what was deployed to it.
func (f *FunctionRuntime) Ensure(ctx context.Context, scope string, spec k8s.DenoRuntimeSpec) error {
	if err := f.RequireSandbox(ctx); err != nil {
		return err
	}
	if spec.RuntimeSecret == "" {
		return errors.New("a function runtime needs its secret")
	}
	if err := imageref.RequirePinned(spec.Image); err != nil {
		return fmt.Errorf("function runtime image: %w", err)
	}
	// Before the lock: a pull takes minutes, and a suspension must not wait on it.
	if err := f.ensureImage(ctx, spec.Image); err != nil {
		return err
	}
	unlock := f.lockScope(scope)
	defer unlock()
	// Every time: provisioning's attachment is lost when its container is recreated, and an
	// unchanged runtime must not leave it unreachable.
	if err := f.ensureNetwork(ctx, scope, f.wantInternal(spec)); err != nil {
		return err
	}
	name, config := functionContainerName(scope), functionConfigHash(spec)
	current, err := f.engine.ContainerInspect(ctx, name)
	switch {
	case err == nil && current.Config.Labels[labelFunctionConfig] == config && current.State.Running:
		return nil
	case err == nil:
		if err := f.engine.ContainerRemove(ctx, current.ID, container.RemoveOptions{Force: true}); err != nil {
			return fmt.Errorf("replace the function runtime: %w", err)
		}
	case !errdefs.IsNotFound(err):
		return fmt.Errorf("read the function runtime: %w", err)
	}
	return f.create(ctx, scope, spec, config)
}

func (f *FunctionRuntime) create(ctx context.Context, scope string, spec k8s.DenoRuntimeSpec, config string) error {
	if err := f.ensureImage(ctx, spec.Image); err != nil {
		return err
	}
	nanoCPUs, memory := k8s.DenoTierLimits(spec.Tier)
	pids := functionPidsLimit
	netName := f.networkName(scope)
	created, err := f.engine.ContainerCreate(ctx, &container.Config{
		Image: spec.Image, User: functionRuntimeUser, Env: functionEnv(spec, memory),
		Labels: map[string]string{labelManaged: "true", labelComponent: componentFunctionRuntime, labelFunctionConfig: config},
	}, &container.HostConfig{
		NetworkMode: container.NetworkMode(netName), Runtime: f.opts.Sandbox,
		CapDrop: []string{"ALL"}, SecurityOpt: []string{noNewPrivileges}, RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		Resources: container.Resources{Memory: memory, MemorySwap: memory, NanoCPUs: nanoCPUs, PidsLimit: &pids},
	}, &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{netName: {}}}, nil, functionContainerName(scope))
	if err != nil {
		return fmt.Errorf("create the function runtime: %w", err)
	}
	if err := f.engine.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		return fmt.Errorf("start the function runtime: %w", err)
	}
	return nil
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
	err := f.engine.ContainerStart(ctx, functionContainerName(scope), container.StartOptions{})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("start the function runtime: %w", err)
	}
	return nil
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
	return nil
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
// a network's options, so one whose route differs from the wanted (a project that gained or lost its
// allowlist) is remade, with the runtime that was on it.
func (f *FunctionRuntime) ensureNetwork(ctx context.Context, scope string, internal bool) error {
	name := f.networkName(scope)
	found, err := f.engine.NetworkInspect(ctx, name, network.InspectOptions{})
	switch {
	case err == nil && found.Internal != internal:
		if err := f.removeRuntime(ctx, scope); err != nil {
			return fmt.Errorf("remake the function runtime's network: %w", err)
		}
	case err != nil && !errdefs.IsNotFound(err):
		return fmt.Errorf("read the function runtime's network: %w", err)
	}
	options := f.apps.networkOptionsFor(name, map[string]string{labelManaged: "true", labelComponent: componentFunctionRuntime})
	options.Internal = internal
	if internal && f.apps.opts.Egress && f.apps.hostIsolation().gateway {
		// Egress is on for the host, not for this runtime: where the engine can, it gets no address on the host either.
		options.Options = IsolatedGatewayOptions()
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
		"RUNTIME_SECRET=" + spec.RuntimeSecret,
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
	sum := sha256.Sum256([]byte(fmt.Sprint(spec.Image, "|", spec.RuntimeSecret, "|", spec.Tier, "|", spec.ProvisioningURL, "|",
		edgefn.EgressEnvValue(edgefn.MergeEgressHosts(spec.AllowedHosts, spec.PlatformHosts)))))
	return hex.EncodeToString(sum[:8])
}
