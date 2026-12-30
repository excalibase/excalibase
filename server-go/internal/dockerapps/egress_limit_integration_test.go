//go:build integration

package dockerapps

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// Run: IT_LIMITER_IMAGE=exc899-limiter:it go test -tags=integration ./internal/dockerapps/ -run TestRealEngineCapsAnAppsEgress -v
// The limiter image is any image whose tc applet is iproute2's (alpine plus iproute2-tc).
// A capped and an uncapped app each send for seven seconds to a receiver on their project network.

func (r *realRig) itSender(name string) *apphost.App {
	return &apphost.App{
		ID: r.appID(name), ProjectID: r.project, Name: name, Image: itBusybox, Port: 8080, Replicas: 1, Tier: domain.Free,
		Args:            []string{"sh", "-c", "mkdir -p /tmp/www; echo ok > /tmp/www/index.html; (sleep 5; yes | nc recv-" + name + " 9000) & exec httpd -f -p 8080 -h /tmp/www"},
		HealthCheckPath: "/", Status: apphost.StatusCreated,
	}
}

func (r *realRig) deployLimitedApp(app *apphost.App, deployID string, limits config.PlanLimits) {
	r.t.Helper()
	opts := RenderOptions("apps.example.com", "default")
	opts.DeployID, opts.EnvRevision, opts.Limits = deployID, "1", limits
	workload, err := k8s.RenderAppWorkload(r.db, app, stubResolver{}, opts)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx := context.Background()
	if err := r.rt.ApplyAppWorkload(ctx, r.db, workload); err != nil {
		r.t.Fatalf("apply %s: %v", deployID, err)
	}
	if err := r.rt.WaitForAppRollout(ctx, r.db, k8s.AppObjectName(app.Name), deployID, 2*time.Minute); err != nil {
		r.t.Fatalf("rollout %s: %v", deployID, err)
	}
}

// receive runs a receiver on the project's network and answers how many bytes it got in twelve seconds.
func (r *realRig) receive(name string) func() int {
	r.t.Helper()
	ctx := context.Background()
	recv := r.prefix + "-recv-" + name
	created, err := r.direct.ContainerCreate(ctx, &container.Config{Image: itBusybox,
		Cmd: []string{"sh", "-c", "timeout 12 nc -l -p 9000 | wc -c"}}, &container.HostConfig{},
		&network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			r.rt.networkName(r.project): {Aliases: []string{"recv-" + name}}}}, nil, recv)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = r.direct.ContainerRemove(ctx, created.ID, container.RemoveOptions{Force: true}) })
	if err := r.direct.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		r.t.Fatal(err)
	}
	return func() int {
		waited, errs := r.direct.ContainerWait(ctx, created.ID, container.WaitConditionNotRunning)
		select {
		case <-waited:
		case err := <-errs:
			r.t.Fatal(err)
		}
		logs, err := r.direct.ContainerLogs(ctx, created.ID, container.LogsOptions{ShowStdout: true})
		if err != nil {
			r.t.Fatal(err)
		}
		var out strings.Builder
		_, _ = stdcopy.StdCopy(&out, io.Discard, logs)
		n, err := strconv.Atoi(strings.TrimSpace(out.String()))
		if err != nil {
			r.t.Fatalf("receiver output %q", out.String())
		}
		return n
	}
}

func TestRealEngineCapsAnAppsEgress(t *testing.T) {
	limiter := os.Getenv("IT_LIMITER_IMAGE")
	if limiter == "" {
		t.Skip("IT_LIMITER_IMAGE names an image whose entrypoint tc is iproute2's")
	}
	itProxyLimiters = []string{limiter}
	t.Cleanup(func() { itProxyLimiters = nil })
	rig := newRealRigWith(t, func(o *Options) { o.EgressLimiterImage = limiter })

	rig.deployLimitedApp(rig.itSender("capped"), "dep-1", config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	capped := rig.receive("capped")
	rig.deployLimitedApp(rig.itSender("free"), "dep-2", config.PlanLimits{})
	uncapped := rig.receive("free")
	// The senders start five seconds after the app; the receivers listen for twelve.
	cappedBytes, uncappedBytes := capped(), uncapped()
	t.Logf("capped app sent %d bytes, uncapped %d bytes in the receivers' window", cappedBytes, uncappedBytes)
	// 1 Mbit/s is 125 KB/s: about 7 s gives under 1 MB with the bucket and the queue.
	if cappedBytes == 0 || cappedBytes > 1_500_000 {
		t.Errorf("capped app moved %d bytes; want 1 Mbit/s over about 7 s (<= 1.5 MB)", cappedBytes)
	}
	if uncappedBytes < 20_000_000 {
		t.Errorf("the uncapped control moved only %d bytes, so the capped number proves nothing", uncappedBytes)
	}
}

// A restart by the engine's own policy loses the qdisc with the network namespace; the watcher puts it back.
func TestRealEngineShapesAnAppTheEngineRestarted(t *testing.T) {
	limiter := os.Getenv("IT_LIMITER_IMAGE")
	if limiter == "" {
		t.Skip("IT_LIMITER_IMAGE names an image whose entrypoint tc is iproute2's")
	}
	itProxyLimiters = []string{limiter}
	t.Cleanup(func() { itProxyLimiters = nil })
	rig := newRealRigWith(t, func(o *Options) { o.EgressLimiterImage = limiter })
	rig.deployLimitedApp(rig.itSender("restarted"), "dep-1", config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go rig.rt.KeepEgressLimited(ctx, 500*time.Millisecond, func(err error) { t.Errorf("watcher: %v", err) })

	list, err := rig.direct.ContainerList(ctx, container.ListOptions{All: true, Filters: labelFilter(labelApp, rig.appID("restarted"))})
	if err != nil || len(list) != 1 {
		t.Fatalf("app containers %d (%v)", len(list), err)
	}
	id := list[0].ID
	tcShow := func() string { return rig.tcShow(id) }
	if got := tcShow(); !strings.Contains(got, "tbf") {
		t.Fatalf("a fresh app is not shaped: %q", got)
	}
	timeout := 10
	if err := rig.direct.ContainerRestart(ctx, id, container.StopOptions{Timeout: &timeout}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(tcShow(), "tbf") && time.Now().Before(deadline) {
		time.Sleep(300 * time.Millisecond)
	}
	if got := tcShow(); !strings.Contains(got, "tbf") {
		t.Fatalf("a restarted app was not shaped again: %q", got)
	}
}

// tcShow reads the app's qdisc from a helper in its namespace.
func (r *realRig) tcShow(id string) string {
	r.t.Helper()
	ctx := context.Background()
	created, err := r.direct.ContainerCreate(ctx, &container.Config{Image: os.Getenv("IT_LIMITER_IMAGE"), User: "0",
		Entrypoint: []string{"tc"}, Cmd: []string{"qdisc", "show", "dev", "eth0"}},
		&container.HostConfig{NetworkMode: sharedNamespaceOf(id), CapAdd: []string{"NET_ADMIN"}}, nil, nil, r.prefix+"-tcshow-"+shortHash(time.Now().String(), 6))
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = r.direct.ContainerRemove(ctx, created.ID, container.RemoveOptions{Force: true}) }()
	if err := r.direct.ContainerStart(ctx, created.ID, container.StartOptions{}); err != nil {
		return ""
	}
	waited, errs := r.direct.ContainerWait(ctx, created.ID, container.WaitConditionNotRunning)
	select {
	case <-waited:
	case <-errs:
	}
	logs, err := r.direct.ContainerLogs(ctx, created.ID, container.LogsOptions{ShowStdout: true})
	if err != nil {
		return ""
	}
	var out strings.Builder
	_, _ = stdcopy.StdCopy(&out, io.Discard, logs)
	return out.String()
}
