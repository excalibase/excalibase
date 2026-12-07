package k8s

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
)

const (
	startupFailed = "Startup probe failed: "
	// minStartupRejections is how many consecutive 4xx startup checks, from the start of the run, prove
	// the app answers its path with a refusal. The kubelet's event limiter (a burst of 25 per pod, then
	// one a few minutes) drops the rest of a one-second probe's events, so the run's first checks are
	// all there is to read (EXC-917).
	minStartupRejections = 10
)

// startupRejection is probeRejection for a fast-switch disk app (EXC-917). Its startup probe fails
// every second, so the readiness probe never runs and its events never come. The kubelet records only
// the first events of the pod, so the rule is weaker than the readiness one, which sees every check of
// the window: the newest startup failure of this run must be a 4xx with at least minStartupRejections
// repeats that began in this run, and nothing else (a refused connection, a 503) may have followed it.
// An app that refuses its path at the start and then warms to a 503 is failed too; the window bounds it.
func startupRejection(pod corev1.Pod, run probedRun, since time.Duration, events []corev1.Event, now time.Time) (reason, message string, bad bool) {
	container := run.container
	if container.StartupProbe.HTTPGet == nil {
		return "", "", false
	}
	period := time.Duration(max(container.StartupProbe.PeriodSeconds, 1)) * time.Second
	var newest *corev1.Event
	var newestLast time.Time
	for i, event := range events {
		_, first, last := eventSpan(event)
		if !aboutContainer(event, pod.Name, container.Name) || first.Before(run.started) {
			continue
		}
		if newest == nil || last.After(newestLast) {
			newest, newestLast = &events[i], last
		}
	}
	if newest == nil {
		return "", "", false
	}
	status, rejected := clientErrorStatusAfter(newest.Message, startupFailed)
	count, first, last := eventSpan(*newest)
	if !rejected || count < minStartupRejections ||
		last.Sub(first) > time.Duration(count+1)*period {
		return "", "", false
	}
	probe := container.StartupProbe
	return probeRejectedReason, fmt.Sprintf(
		"the health check GET %s on port %s answered HTTP %s on its first %d checks and the app has not become ready in %s; "+
			"the app is running but does not serve that path: fix healthCheckPath or serve it",
		probe.HTTPGet.Path, probe.HTTPGet.Port.String(), status, count, since.Round(time.Second)), true
}
