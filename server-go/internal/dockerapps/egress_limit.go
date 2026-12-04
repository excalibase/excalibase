package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
)

// A plan's egress cap (EXC-899) is a token-bucket qdisc on the app's own
// network interface, set from a helper container that shares the app's network
// namespace and holds NET_ADMIN, so the app itself never does. Docker has no
// bandwidth option; the qdisc lives in the namespace and goes with it whenever
// the engine restarts the app, so every start sets it again (start, and the
// KeepEgressLimited watcher for restarts the engine makes by its own policy).

const (
	labelEgressBPS         = "excalibase.egress-bps"
	componentEgressLimiter = "egress-limiter"
	// limiterWait bounds one run of the helper; it only sets a qdisc.
	limiterWait = 30 * time.Second
	// limiterMinBurstKbit is the bucket at low rates: at least a few packets, so a burst is
	// not dropped. It grows with the rate (limiterBurstDivisor), or a fast cap would starve.
	// latency bounds how long a packet may queue.
	limiterMinBurstKbit = 32
	limiterBurstDivisor = 250_000
	limiterLatency      = "400ms"
	appInterface        = "eth0"
)

// ErrEgressLimiterUnavailable refuses an app that must be capped where nothing
// can cap it: it would otherwise run without its plan's limit.
var ErrEgressLimiterUnavailable = errors.New("the plan's outbound bandwidth cap cannot be enforced on this host: no egress limiter image is configured (APP_EGRESS_LIMITER_IMAGE)")

// requireLimiter fails closed before anything of the app is created.
func (r *Runtime) requireLimiter(spec containerSpec) error {
	if spec.EgressBitsPerSecond > 0 && r.opts.EgressLimiterImage == "" {
		return ErrEgressLimiterUnavailable
	}
	return nil
}

// limiterCommand is the qdisc the helper sets on the app's interface.
func limiterCommand(bitsPerSecond int64) []string {
	burstKbit := max(limiterMinBurstKbit, bitsPerSecond/limiterBurstDivisor)
	return []string{"qdisc", "replace", "dev", appInterface, "root", "tbf",
		"rate", strconv.FormatInt(bitsPerSecond, 10) + "bit",
		"burst", strconv.FormatInt(burstKbit, 10) + "kbit", "latency", limiterLatency}
}

// sharedNamespaceOf is the network mode that runs a container in another's network namespace.
func sharedNamespaceOf(id string) container.NetworkMode {
	return container.NetworkMode(fmt.Sprintf("container:%s", id))
}

func limiterName(id string) string { return "excalibase-limit-" + shortHash(id, 12) }

// shape caps the running container's egress and remembers which start it did.
func (r *Runtime) shape(ctx context.Context, id string, bitsPerSecond int64) error {
	if r.opts.EgressLimiterImage == "" {
		return ErrEgressLimiterUnavailable
	}
	unlock := r.lockShaping(id)
	defer unlock()
	// The start is read first: a restart while the qdisc is being set then differs from it and is shaped again.
	inspect, err := r.engine.ContainerInspect(ctx, id)
	if err != nil {
		return fmt.Errorf("read %s before limiting it: %w", id, err)
	}
	if inspect.ContainerJSONBase == nil || inspect.State == nil || !inspect.State.Running {
		return fmt.Errorf("limit %s: it is not running", id)
	}
	if err := r.runLimiter(ctx, id, bitsPerSecond); err != nil {
		return err
	}
	r.shapedMu.Lock()
	defer r.shapedMu.Unlock()
	if r.shaped == nil {
		r.shaped = map[string]string{}
	}
	r.shaped[id] = inspect.State.StartedAt
	return nil
}

// lockShaping serialises the helpers of one container: a start-time shape and the watcher
// would otherwise both create the helper by the same name.
func (r *Runtime) lockShaping(id string) func() {
	lock, _ := r.shapeLocks.LoadOrStore(id, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	return mutex.Unlock
}

func (r *Runtime) runLimiter(ctx context.Context, id string, bitsPerSecond int64) error {
	if err := r.pullLimiterImage(ctx); err != nil {
		return err
	}
	host := &container.HostConfig{
		NetworkMode: sharedNamespaceOf(id),
		CapDrop:     []string{"ALL"}, CapAdd: []string{"NET_ADMIN"},
		SecurityOpt: []string{"no-new-privileges"}, ReadonlyRootfs: true, AutoRemove: false,
	}
	config := &container.Config{
		Image: r.opts.EgressLimiterImage, User: "0", Entrypoint: []string{"tc"}, Cmd: limiterCommand(bitsPerSecond),
		Labels: map[string]string{labelManaged: "true", labelComponent: componentEgressLimiter},
	}
	name := limiterName(id)
	// A helper a crashed shape left behind would hold the name for ever.
	if err := r.engine.ContainerRemove(ctx, name, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("clear the old egress limiter of %s: %w", id, err)
	}
	created, err := r.engine.ContainerCreate(ctx, config, host, &network.NetworkingConfig{}, nil, name)
	if err != nil {
		return fmt.Errorf("create the egress limiter for %s: %w", id, err)
	}
	runErr := r.runToCompletion(ctx, created.ID)
	removeErr := r.engine.ContainerRemove(context.WithoutCancel(ctx), created.ID, container.RemoveOptions{Force: true, RemoveVolumes: true})
	if runErr != nil {
		return fmt.Errorf("limit the outbound bandwidth of %s: %w", id, runErr)
	}
	return removeErr
}

func (r *Runtime) runToCompletion(ctx context.Context, id string) error {
	waitCtx, cancel := context.WithTimeout(ctx, limiterWait)
	defer cancel()
	if err := r.engine.ContainerStart(waitCtx, id, container.StartOptions{}); err != nil {
		return fmt.Errorf("start the egress limiter: %w", err)
	}
	results, errs := r.engine.ContainerWait(waitCtx, id, container.WaitConditionNotRunning)
	select {
	case result := <-results:
		if result.StatusCode != 0 {
			return fmt.Errorf("the egress limiter exited with status %d: %s", result.StatusCode, r.limiterOutput(ctx, id))
		}
		return nil
	case err := <-errs:
		return fmt.Errorf("wait for the egress limiter: %w", err)
	case <-waitCtx.Done():
		return fmt.Errorf("the egress limiter did not finish: %w", waitCtx.Err())
	}
}

// limiterOutput is what tc printed, so a refused qdisc is diagnosed from the error alone.
func (r *Runtime) limiterOutput(ctx context.Context, id string) string {
	stdout, stderr, err := r.toolOutput(context.WithoutCancel(ctx), id)
	if err != nil {
		return "no output: " + err.Error()
	}
	return strings.TrimSpace(stderr + " " + stdout)
}

func (r *Runtime) pullLimiterImage(ctx context.Context) error {
	r.limiterPullMu.Lock()
	defer r.limiterPullMu.Unlock()
	if r.limiterPulled {
		return nil
	}
	// The operator pins the image by digest, so one already on the host is the right one.
	if _, err := r.engine.ImageInspect(ctx, r.opts.EgressLimiterImage); err != nil {
		if err := r.pullImage(ctx, r.opts.EgressLimiterImage, nil); err != nil {
			return err
		}
	}
	r.limiterPulled = true
	return nil
}

// shapeStarted caps each of ids that carries a cap, right after the engine started it. A
// container that cannot be capped is stopped: it must not serve without its limit.
func (r *Runtime) shapeStarted(ctx context.Context, ids []string) error {
	for _, id := range ids {
		inspect, err := r.engine.ContainerInspect(ctx, id)
		if err != nil {
			return fmt.Errorf("read %s: %w", id, err)
		}
		bits, capped := egressCap(inspect.Config)
		if !capped {
			continue
		}
		if err := r.shape(ctx, id, bits); err != nil {
			return errors.Join(err, r.stop(context.WithoutCancel(ctx), id))
		}
	}
	return nil
}

func egressCap(config *container.Config) (int64, bool) {
	if config == nil {
		return 0, false
	}
	bits, err := strconv.ParseInt(config.Labels[labelEgressBPS], 10, 64)
	return bits, err == nil && bits > 0
}

// ReapplyEgressLimits shapes every running capped app container whose start
// is not the one it was last shaped for: one the engine restarted by its own
// policy, or one this process has not seen. It returns the first failure after trying all.
func (r *Runtime) ReapplyEgressLimits(ctx context.Context) error {
	if r.opts.EgressLimiterImage == "" {
		return nil
	}
	list, err := r.cappedContainers(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, summary := range list {
		if _, capped := summary.Labels[labelEgressBPS]; !capped || !isUp(summary) {
			continue
		}
		errs = append(errs, r.reshape(ctx, summary.ID))
	}
	return errors.Join(errs...)
}

// cappedContainers lists what carries a plan's cap: app replicas and, on a host that runs them, function runtimes.
func (r *Runtime) cappedContainers(ctx context.Context) ([]container.Summary, error) {
	var all []container.Summary
	for _, component := range []string{componentApp, componentFunctionRuntime} {
		list, err := r.engine.ContainerList(ctx, container.ListOptions{Filters: labelFilter(labelComponent, component)})
		if err != nil {
			return nil, fmt.Errorf("list %s containers: %w", component, err)
		}
		all = append(all, list...)
	}
	return all, nil
}

func (r *Runtime) reshape(ctx context.Context, id string) error {
	inspect, err := r.engine.ContainerInspect(ctx, id)
	if err != nil || inspect.ContainerJSONBase == nil || inspect.State == nil || !inspect.State.Running {
		return nil
	}
	bits, capped := egressCap(inspect.Config)
	if !capped {
		return nil
	}
	r.shapedMu.Lock()
	seen := r.shaped[id]
	r.shapedMu.Unlock()
	if seen == inspect.State.StartedAt {
		return nil
	}
	// An app the engine restarted must not keep serving without its cap.
	if err := r.shape(ctx, id, bits); err != nil {
		return errors.Join(err, r.stop(context.WithoutCancel(ctx), id))
	}
	return nil
}

// KeepEgressLimited sets the cap again on every capped app the engine
// restarts, until ctx ends. An app restarted by the engine runs uncapped for at
// most one interval.
func (r *Runtime) KeepEgressLimited(ctx context.Context, interval time.Duration, onError func(error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := r.ReapplyEgressLimits(ctx); err != nil && ctx.Err() == nil {
			onError(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func egressBitsOf(labels map[string]string) int64 {
	bits, err := strconv.ParseInt(labels[labelEgressBPS], 10, 64)
	if err != nil || bits < 0 {
		return 0
	}
	return bits
}
