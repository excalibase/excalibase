package k8s

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

const (
	// A refused port also fits an app that is still starting, so it is told early only where the image names other
	// ports than the one that was set.
	otherPortPatience = 45 * time.Second
	silentPatience    = 2 * time.Minute
	// silentReadEvery spaces the reads of a pod's events: the client's rate is shared by every wait of the server.
	silentReadEvery = 10 * time.Second
	// silentMemory is how old the newest refusal may be for a health check over HTTP. The kubelet drops most events
	// of a pod that fails for long and lets one through every five minutes; the port may have answered with an
	// error since. A check of the port alone ends the wait as soon as it is answered, so there age says nothing.
	silentMemory = 6 * time.Minute

	connectionRefused = "connection refused"
)

type portSilentKey struct{}

// OnPortSilent has a wait under ctx tell the port that nobody answers on although the app runs, and 0 once that is
// over. imagePorts are the ports the image names. The wait goes on either way (EXC-1593).
func OnPortSilent(ctx context.Context, imagePorts []int32, tell func(port int32, imagePorts []int32)) context.Context {
	return context.WithValue(ctx, portSilentKey{}, &PortWatch{ImagePorts: imagePorts, tell: tell})
}

// PortWatch is what one wait knows of the app's port.
type PortWatch struct {
	ImagePorts []int32
	tell       func(port int32, imagePorts []int32)
	silent     int32
	read       time.Time
}

type portWatchKey struct{}

// NewPortWatch is the watch of one wait under ctx, which tells whoever asked with OnPortSilent.
func NewPortWatch(ctx context.Context) *PortWatch {
	watch := &PortWatch{tell: func(int32, []int32) { /* nobody asked */ }}
	if asked, ok := ctx.Value(portSilentKey{}).(*PortWatch); ok {
		watch.ImagePorts, watch.tell = asked.ImagePorts, asked.tell
	}
	return watch
}

// Patience is how long a container may run with a refused port before that is told.
func (w *PortWatch) Patience(port int32) time.Duration {
	if len(w.ImagePorts) > 0 && !slices.Contains(w.ImagePorts, port) {
		return otherPortPatience
	}
	return silentPatience
}

// Settle records the port nobody answers on, or 0, and tells a change.
func (w *PortWatch) Settle(port int32) {
	if w.silent == port {
		return
	}
	w.silent = port
	w.tell(port, w.ImagePorts)
}

// Explain adds to a wait that ran out of time that nobody answered on the app's port, if that is what it last saw.
func (w *PortWatch) Explain(err error) error {
	if w.silent == 0 {
		return err
	}
	return &PortSilentError{Port: w.silent, ImagePorts: w.ImagePorts, err: err}
}

// PortSilentError is a rollout that ran out of time while the app ran and its port was refused.
type PortSilentError struct {
	Port       int32
	ImagePorts []int32
	err        error
}

func (e *PortSilentError) Error() string {
	return fmt.Sprintf("%v; the app ran and nothing answered on port %d", e.err, e.Port)
}

func (e *PortSilentError) Unwrap() error { return e.err }

// watchPort looks whether the rollout's pods run without anybody answering on the app's port.
func (c *Client) watchPort(ctx context.Context, namespace string, pods []corev1.Pod, now time.Time) {
	watch, ok := ctx.Value(portWatchKey{}).(*PortWatch)
	if !ok {
		return
	}
	waiting := unansweredPods(watch, pods, now)
	if len(waiting) == 0 {
		watch.Settle(0)
		return
	}
	if now.Sub(watch.read) < silentReadEvery {
		return
	}
	watch.read = now
	for _, pod := range waiting {
		if newest := newestProbeFailure(pod, c.podEvents(ctx, namespace, pod.name, eventUnhealthy)); newest != nil {
			if pod.refused(*newest, now) {
				watch.Settle(pod.port)
				return
			}
			watch.Settle(0)
		}
		// Without an event of this run nothing is known anew: what was seen before stands.
	}
}

// unansweredPod is a pod whose app has run long enough without passing its check.
type unansweredPod struct {
	name string
	port int32
	http bool
	run  probedRun
}

// unansweredPods is empty when any copy answers: then the port is right.
func unansweredPods(watch *PortWatch, pods []corev1.Pod, now time.Time) []unansweredPod {
	var waiting []unansweredPod
	for _, pod := range pods {
		for _, status := range pod.Status.ContainerStatuses {
			if status.Ready {
				return nil
			}
			spec, ok := containerSpec(pod, status.Name)
			if !ok || spec.ReadinessProbe == nil || status.State.Running == nil {
				continue
			}
			port, http := probePort(spec.ReadinessProbe)
			started := status.State.Running.StartedAt.Time
			if port == 0 || now.Sub(started) < watch.Patience(port) {
				continue
			}
			waiting = append(waiting, unansweredPod{name: pod.Name, port: port, http: http, run: probedRun{container: spec, started: started}})
		}
	}
	return waiting
}

func probePort(probe *corev1.Probe) (port int32, http bool) {
	switch {
	case probe.HTTPGet != nil:
		return probe.HTTPGet.Port.IntVal, true
	case probe.TCPSocket != nil:
		return probe.TCPSocket.Port.IntVal, false
	}
	return 0, false
}

// newestProbeFailure is the newest failed check of the container's current run.
func newestProbeFailure(pod unansweredPod, events []corev1.Event) *corev1.Event {
	var newest *corev1.Event
	var newestLast time.Time
	for i, event := range events {
		_, _, last := eventSpan(event)
		if !aboutContainer(event, pod.name, pod.run.container.Name) || last.Before(pod.run.started) || last.Before(newestLast) {
			continue
		}
		newest, newestLast = &events[i], last
	}
	return newest
}

func (p unansweredPod) refused(event corev1.Event, now time.Time) bool {
	if !strings.HasPrefix(event.Message, readinessFailed) && !strings.HasPrefix(event.Message, startupFailed) {
		return false
	}
	_, _, last := eventSpan(event)
	return strings.Contains(event.Message, connectionRefused) && (!p.http || now.Sub(last) <= silentMemory)
}

// ranOut is whether a wait under waitCtx ended because its own time was over, and not ctx's. The client's rate limiter
// refuses a call that would pass the deadline shortly before the deadline has come, in words of its own.
func ranOut(ctx, waitCtx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
		return true
	}
	outer, bounded := ctx.Deadline()
	own, _ := waitCtx.Deadline()
	return err != nil && strings.Contains(err.Error(), "would exceed context deadline") && (!bounded || outer.After(own))
}
