package dockerapps

import (
	"context"
	"fmt"
	"time"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// readiness follows a set of containers the way the kubelet's readiness probe
// and a Deployment's minReadySeconds do: each must pass its probe and keep
// passing for MinReady without restarting.
type readiness struct {
	runtime  *Runtime
	since    map[string]time.Time
	restarts map[string]int
	// port tells when nothing answers on the app's port. Of the check under way, silent is that port, and unread is
	// that the engine did not say how a copy's port answers.
	port   *k8s.PortWatch
	silent int32
	unread bool
	named  bool
	// routed is set once an early-routed deploy has had its route moved.
	routed bool
}

func newReadiness(ctx context.Context, r *Runtime) *readiness {
	return &readiness{runtime: r, port: k8s.NewPortWatch(ctx), since: map[string]time.Time{}, restarts: map[string]int{}}
}

// check is true once every container is ready; a container that keeps
// crashing, or is removed under the watch, fails it.
func (w *readiness) check(ctx context.Context, ids []string) (bool, error) {
	all := true
	w.silent, w.unread = 0, false
	for _, id := range ids {
		ready, err := w.ready(ctx, id)
		if err != nil {
			return false, err
		}
		all = all && ready
	}
	w.settlePort()
	return all, nil
}

// settlePort tells what the check saw of the port. Without a new reading, as when the wait's time ends in the middle
// of a check, what was seen before stands.
func (w *readiness) settlePort() {
	switch {
	case len(w.since) > 0:
		w.port.Settle(0) // a copy is reached, so the port is right
	case w.silent != 0 || !w.unread:
		w.port.Settle(w.silent)
	}
}

func (w *readiness) ready(ctx context.Context, id string) (bool, error) {
	inspect, err := w.runtime.engine.ContainerInspect(ctx, id)
	if errdefs.IsNotFound(err) {
		return false, fmt.Errorf("container %s was removed during the rollout", id)
	}
	if err != nil || inspect.ContainerJSONBase == nil || inspect.State == nil || inspect.Config == nil {
		w.unread = true
		return false, nil
	}
	running := inspect.State.Running && !inspect.State.Restarting
	if !running && inspect.RestartCount >= w.runtime.opts.CrashRestarts {
		return false, fmt.Errorf("container %s keeps exiting (restarted %d times, last exit code %d)",
			inspect.Name, inspect.RestartCount, inspect.State.ExitCode)
	}
	probe, ok := probeOf(inspect.Config.Labels)
	if !ok {
		return false, fmt.Errorf("container %s has no readiness check", inspect.Name)
	}
	if !running || inspect.RestartCount != w.restarts[id] || !w.passes(ctx, id, probe, inspect) {
		w.restarts[id] = inspect.RestartCount
		delete(w.since, id)
		return false, nil
	}
	first, seen := w.since[id]
	if !seen {
		w.since[id] = time.Now()
		return w.runtime.opts.MinReady == 0, nil
	}
	return time.Since(first) >= w.runtime.opts.MinReady, nil
}

// passes runs the container's check and keeps in mind a port that is refused although the container has run for long.
func (w *readiness) passes(ctx context.Context, id string, probe probeSpec, inspect container.InspectResponse) bool {
	code, ran := w.runtime.runProbe(ctx, id, probe)
	if !ran || code != probeRefused {
		w.unread = w.unread || !ran
		return ran && code == 0
	}
	if !w.named {
		w.nameImagePorts(ctx, inspect.Image)
	}
	port := int32(probe.Port)
	started, err := time.Parse(time.RFC3339Nano, inspect.State.StartedAt)
	if err == nil && time.Since(started) >= w.port.Patience(port) {
		w.silent = port
	}
	return false
}

// nameImagePorts reads the ports the image names; an image the engine cannot describe now is asked again.
func (w *readiness) nameImagePorts(ctx context.Context, image string) {
	if ports, err := w.runtime.imagePorts(ctx, image); err == nil {
		w.named, w.port.ImagePorts = true, ports
	}
}

// answered is true when every container passed its latest readiness check (and every one since it
// first passed), whether or not it has stayed ready for MinReady yet.
func (w *readiness) answered(ids []string) bool {
	for _, id := range ids {
		if _, seen := w.since[id]; !seen {
			return false
		}
	}
	return len(ids) > 0
}
