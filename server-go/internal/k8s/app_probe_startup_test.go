package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	startupNotFound404 = "Startup probe failed: HTTP probe failed with statuscode: 404"
	startupUnavailable = "Startup probe failed: HTTP probe failed with statuscode: 503"
	startupRefused     = `Startup probe failed: Get "http://10.0.0.1:8080/healthz": dial tcp 10.0.0.1:8080: connect: connection refused`
)

// fastSwitchPod is a disk app's pod under the fast-switch probes: a startup check every second, so
// the readiness check has not run and only startup-probe events exist.
func fastSwitchPod(started time.Time, path string) corev1.Pod {
	pod := probingPod(started, httpProbe(path))
	container := &pod.Spec.Containers[0]
	container.ReadinessProbe.InitialDelaySeconds = 0
	container.ReadinessProbe.PeriodSeconds = 2
	container.StartupProbe = &corev1.Probe{
		ProbeHandler: container.ReadinessProbe.ProbeHandler, PeriodSeconds: 1, FailureThreshold: switchStartupFailures,
	}
	return pod
}

// startupEvent is what the kubelet keeps of a one-second startup check: it records the first
// events of a pod and then drops the rest, so the event covers only the start of the run.
func startupEvent(message string, first time.Time, count int32) corev1.Event {
	event := unhealthyEvent(message, count, first.Add(time.Duration(count)*time.Second))
	event.FirstTimestamp = metav1.NewTime(first)
	return event
}

// EXC-917: on the fast-switch probes the readiness probe never runs while the startup probe fails,
// so a 4xx health path was only caught by the deploy timeout.
func TestProbeRejection_FailsA4xxStartupProbeOfAFastSwitchApp(t *testing.T) {
	now := time.Now()
	started := now.Add(-probeRejectionWindow - 10*time.Second)
	pod := fastSwitchPod(started, "/healthz")
	events := []corev1.Event{startupEvent(startupNotFound404, started.Add(3*time.Second), 20)}

	reason, message, bad := probeRejection(pod, events, now)
	if !bad || reason != probeRejectedReason {
		t.Fatalf("probeRejection = %q %q %v, want a %s", reason, message, bad, probeRejectedReason)
	}
	for _, want := range []string{"/healthz", "404", "healthCheckPath"} {
		if !strings.Contains(message, want) {
			t.Errorf("message %q does not name %s", message, want)
		}
	}
}

func TestProbeRejection_FastSwitchLeavesWhatIsNotARefusalToTheDeadline(t *testing.T) {
	now := time.Now()
	started := now.Add(-probeRejectionWindow - 10*time.Second)
	first := started.Add(5 * time.Second)
	sparse := startupEvent(startupNotFound404, first, 20)
	sparse.LastTimestamp = metav1.NewTime(first.Add(90 * time.Second))
	laterThanRefusal := startupEvent(startupUnavailable, first.Add(30*time.Second), 5)
	cases := map[string][]corev1.Event{
		"too few checks":               {startupEvent(startupNotFound404, first, 3)},
		"503 while warming":            {startupEvent(startupUnavailable, first, 20)},
		"connection refused":           {startupEvent(startupRefused, first, 20)},
		"answer changed after a 404":   {startupEvent(startupNotFound404, first, 20), laterThanRefusal},
		"began in an earlier run":      {startupEvent(startupNotFound404, started.Add(-time.Minute), 20)},
		"readiness event, not startup": {unhealthyEvent(notFound404, 20, now)},
		"4xx mixed with other answers": {sparse},
		"no events":                    nil,
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			pod := fastSwitchPod(started, "/healthz")
			if reason, message, bad := probeRejection(pod, events, now); bad {
				t.Fatalf("failed early: %s %s", reason, message)
			}
		})
	}
	young := fastSwitchPod(now.Add(-probeRejectionWindow+20*time.Second), "/healthz")
	if _, _, bad := probeRejection(young, []corev1.Event{startupEvent(startupNotFound404, now.Add(-90*time.Second), 20)}, now); bad {
		t.Fatal("a container younger than the window was failed")
	}
}

// The rollout reads the pod's events from the cluster and fails long before the deploy timeout.
func TestWaitForAppRollout_FailsAFastSwitchAppWithARejectedHealthPath(t *testing.T) {
	now := time.Now()
	started := now.Add(-probeRejectionWindow - 30*time.Second)
	pod := fastSwitchPod(started, "/nope")
	c := seedRollingPod(t, pod.Status)
	ctx := context.Background()
	seeded, err := c.clientset.CoreV1().Pods(testNamespace).Get(ctx, "app-web-abc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	seeded.Spec = pod.Spec
	if _, err := c.clientset.CoreV1().Pods(testNamespace).Update(ctx, seeded, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	event := startupEvent(startupNotFound404, started.Add(2*time.Second), 20)
	if _, err := c.clientset.CoreV1().Events(testNamespace).Create(ctx, &event, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	err = assertRolloutFails(t, c, probeRejectedReason)
	if !strings.Contains(err.Error(), "/nope") || !strings.Contains(err.Error(), "404") {
		t.Errorf("error must name the path and the answer: %v", err)
	}
}
