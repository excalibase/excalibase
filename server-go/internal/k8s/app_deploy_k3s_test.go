//go:build live

package k8s

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// Run with: go test ./internal/k8s/ -tags=integration -run TestK3sAppDeploy -v -timeout 30m
func TestK3sAppDeploy(t *testing.T) {
	for _, platform := range gvisorPlatforms {
		t.Run(platform, func(t *testing.T) { exerciseAppDeploy(t, platform) })
	}
}

func exerciseAppDeploy(t *testing.T, platform string) {
	g := startGVisorK3s(t, platform)
	namespace := g.createNamespace(t, "org1-proj1")
	t.Run("non-root image rolls out", func(t *testing.T) { checkGoodImageRollsOut(t, g, namespace) })
	t.Run("missing image fails fast", func(t *testing.T) { checkMissingImageFailsFast(t, g, namespace) })
	t.Run("crashing image fails only after repeated restarts", func(t *testing.T) { checkCrashLoopTolerance(t, g, namespace) })
	t.Run("fixed image recovers after a failed deploy", func(t *testing.T) { checkRecoveryAfterFailure(t, g, namespace) })
	// The probe is the kubelet's, not the sandbox's: one platform shows it.
	if platform == gvisorPlatformSystrap {
		t.Run("a health path the app answers with 404 fails before the deadline", func(t *testing.T) { checkRejectedHealthPathFailsFast(t, g, namespace) })
		for name, disk := range map[string]bool{"stock": false, "disk": true} {
			t.Run("a wrong port is told within a minute, "+name+" probes", func(t *testing.T) { checkWrongPortIsTold(t, g, namespace, "port-"+name, disk) })
		}
	}
}

// EXC-651: the kubelet's own probe events carry the answer; the deploy fails
// with it once the window has passed, long before a 10-minute deadline.
func checkRejectedHealthPathFailsFast(t *testing.T, g *gvisorCluster, namespace string) {
	app := liveApp("wrongpath", testimages.NginxUnprivileged127, 8080)
	app.HealthCheckPath = "/nope"
	start := time.Now()
	err := g.deployApp(t, namespace, app, 10*time.Minute)
	elapsed := time.Since(start)
	t.Logf("wrong health path after %s: %v", elapsed.Round(time.Second), err)
	if !errors.Is(err, ErrAppRollout) || !strings.Contains(err.Error(), probeRejectedReason) ||
		!strings.Contains(err.Error(), "/nope") || !strings.Contains(err.Error(), "404") {
		t.Fatalf("want a rejected health check naming /nope and 404, got %v", err)
	}
	if elapsed < probeRejectionWindow {
		t.Errorf("failed after %s, before the %s window", elapsed, probeRejectionWindow)
	}
	if elapsed > probeRejectionWindow+2*time.Minute {
		t.Errorf("took %s, want a failure soon after the %s window", elapsed, probeRejectionWindow)
	}
}

// EXC-1593: the image listens on 8080, the app is set to 9090. The kubelet's events must carry the refusal for both
// kinds of probes, early enough, and still at the end of the wait; the right port must need no waiting.
func checkWrongPortIsTold(t *testing.T, g *gvisorCluster, namespace, name string, diskProbes bool) {
	const timeout = 4 * time.Minute
	deploy := func(port int, tell func(int32, []int32)) error {
		app := liveApp(name, testimages.NginxUnprivileged127, port)
		workload, err := RenderAppWorkload(namespace, app, nil, AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: liveRoute, DeployID: liveDeployID})
		if err == nil && diskProbes {
			err = useFastSwitchProbes(workload.Deployment)
		}
		if err == nil {
			err = g.client.ApplyAppWorkload(t.Context(), namespace, workload)
		}
		if err != nil {
			t.Fatal(err)
		}
		return g.client.WaitForAppRollout(OnPortSilent(t.Context(), []int32{8080}, tell), namespace, AppObjectName(name), liveDeployID, timeout)
	}
	var told []int32
	var after time.Duration
	err := deploy(9090, func(port int32, _ []int32) {
		told = append(told, port)
		if len(told) == 1 {
			after = time.Since(g.appPod(t, namespace, name).Status.ContainerStatuses[0].State.Running.StartedAt.Time)
		}
	})
	t.Logf("told %v, first %s after the container ran: %v", told, after.Round(time.Second), err)
	var silent *PortSilentError
	if !slices.Equal(told, []int32{9090}) || after > time.Minute || !errors.As(err, &silent) || silent.Port != 9090 {
		t.Errorf("want port 9090 told once within a minute and named at the end")
	}
	told = nil
	start := time.Now()
	if err := deploy(8080, func(port int32, _ []int32) { told = append(told, port) }); err != nil || len(told) != 0 {
		t.Errorf("the right port: told %v, %v", told, err)
	}
	t.Logf("the right port was ready after %s", time.Since(start).Round(time.Second))
}

func checkGoodImageRollsOut(t *testing.T, g *gvisorCluster, namespace string) {
	if err := g.deployApp(t, namespace, liveApp("good", testimages.NginxUnprivileged127, 8080), 3*time.Minute); err != nil {
		t.Fatalf("want success, got %v", err)
	}
}

func checkMissingImageFailsFast(t *testing.T, g *gvisorCluster, namespace string) {
	start := time.Now()
	err := g.deployApp(t, namespace, liveApp("missing", "docker.io/excalibase/does-not-exist:0", 8080), 3*time.Minute)
	if !errors.Is(err, ErrAppRollout) || !strings.Contains(err.Error(), "Image") {
		t.Fatalf("want an image pull failure, got %v", err)
	}
	if time.Since(start) > 2*time.Minute {
		t.Errorf("took %s, want fail fast", time.Since(start))
	}
	t.Logf("missing image: %v", err)
}

func checkCrashLoopTolerance(t *testing.T, g *gvisorCluster, namespace string) {
	start := time.Now()
	err := g.deployApp(t, namespace, liveApp("crashing", testimages.Busybox136, 8080), 4*time.Minute)
	t.Logf("crashing image after %s: %v", time.Since(start).Round(time.Second), err)
	if !errors.Is(err, ErrAppRollout) || !strings.Contains(err.Error(), "CrashLoopBackOff") {
		t.Fatalf("want a crash-loop failure, got %v", err)
	}
	restarts := g.appPod(t, namespace, "crashing").Status.ContainerStatuses[0].RestartCount
	t.Logf("crashing image restarts at failure: %d", restarts)
	if restarts < crashLoopRestartLimit {
		t.Errorf("failed after %d restarts, want at least %d", restarts, crashLoopRestartLimit)
	}
}

func checkRecoveryAfterFailure(t *testing.T, g *gvisorCluster, namespace string) {
	if err := g.deployApp(t, namespace, liveApp("flaky", "docker.io/excalibase/does-not-exist:0", 8080), time.Minute); err == nil {
		t.Fatal("setup: want the bad deploy to fail")
	}
	if err := g.deployApp(t, namespace, liveApp("flaky", testimages.NginxUnprivileged127, 8080), 3*time.Minute); err != nil {
		t.Fatalf("want the fixed deploy to succeed, got %v", err)
	}
}
