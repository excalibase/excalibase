package dockerapps

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const testLimiterImage = "tools-limiter:1"

func limitedOptions(limits config.PlanLimits) k8s.AppRenderOptions {
	opts := renderOptions()
	opts.Limits = limits
	return opts
}

func (h *harness) deployLimited(limits config.PlanLimits, deployID string) error {
	h.t.Helper()
	opts := limitedOptions(limits)
	opts.DeployID = deployID
	workload, err := k8s.RenderAppWorkload(testDB, freeApp(), stubResolver{}, opts)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.rt.ApplyAppWorkload(context.Background(), testDB, workload)
}

func withLimiter(o *Options) { o.EgressLimiterImage = testLimiterImage }

func (e *fakeEngine) limiters() []*fakeContainer {
	var out []*fakeContainer
	for _, c := range e.containers {
		if c.config.Labels[labelComponent] == componentEgressLimiter {
			out = append(out, c)
		}
	}
	return out
}

func TestAnUnlimitedAppStartsNoLimiter(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	for _, call := range h.engine.calls {
		if strings.Contains(call, "limit") {
			t.Errorf("an unlimited app must not touch the limiter: %v", h.engine.calls)
		}
	}
	for _, c := range h.engine.appContainers("app-01") {
		if _, ok := c.config.Labels[labelEgressBPS]; ok {
			t.Errorf("an unlimited container carries the cap label: %v", c.config.Labels)
		}
	}
}

func TestALimitedAppIsShapedInItsOwnNetworkNamespaceOnceStarted(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	apps := h.engine.appContainers("app-01")
	if len(apps) != 1 || apps[0].config.Labels[labelEgressBPS] != "1000000" {
		t.Fatalf("apps %+v", apps)
	}
	var shaped *fakeContainer
	for _, c := range h.engine.created {
		if c.config.Labels[labelComponent] == componentEgressLimiter {
			shaped = c
		}
	}
	if shaped == nil {
		t.Fatalf("no limiter ran: %v", h.engine.calls)
	}
	if shaped.config.Image != testLimiterImage {
		t.Errorf("image %q", shaped.config.Image)
	}
	if got := string(shaped.host.NetworkMode); got != "container:"+apps[0].id {
		t.Errorf("the limiter must share the app's network namespace, not the host's: %q", got)
	}
	if !slices.Equal(shaped.host.CapAdd, []string{"NET_ADMIN"}) || !slices.Equal(shaped.host.CapDrop, []string{"ALL"}) {
		t.Errorf("caps add %v drop %v", shaped.host.CapAdd, shaped.host.CapDrop)
	}
	if !shaped.host.ReadonlyRootfs || !slices.Contains(shaped.host.SecurityOpt, "no-new-privileges") || shaped.host.Privileged {
		t.Errorf("the limiter must be locked down: %+v", shaped.host)
	}
	command := strings.Join(append(slices.Clone(shaped.config.Entrypoint), shaped.config.Cmd...), " ")
	for _, want := range []string{"tc", "qdisc", "replace", "dev eth0", "root", "tbf", "rate 1000000bit", "burst 32kbit"} {
		if !strings.Contains(command, want) {
			t.Errorf("limiter command %q lacks %q", command, want)
		}
	}
	if len(h.engine.limiters()) != 0 {
		t.Error("the limiter is removed once it has run")
	}
	ran := slices.IndexFunc(h.engine.calls, func(c string) bool { return strings.HasPrefix(c, "start excalibase-limit-") })
	started := slices.IndexFunc(h.engine.calls, func(c string) bool { return strings.HasPrefix(c, "start excalibase-app-") })
	if started < 0 || ran < started {
		t.Errorf("the limiter runs after the app starts: %v", h.engine.calls)
	}
}

func TestALimitedAppIsRefusedWhereNoLimiterIsConfigured(t *testing.T) {
	h := newHarness(t, nil)
	err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1")
	if !errors.Is(err, ErrEgressLimiterUnavailable) {
		t.Fatalf("err = %v, want ErrEgressLimiterUnavailable: an app that cannot be capped must not run unlimited", err)
	}
	if len(h.engine.appContainers("app-01")) != 0 {
		t.Errorf("an app was created anyway: %v", h.engine.calls)
	}
}

func TestAnAppWhoseLimiterFailsIsStoppedAndTheDeployFails(t *testing.T) {
	h := newHarness(t, withLimiter)
	h.engine.toolOutput = func(cmd []string) (string, int) { return "RTNETLINK answers: Operation not permitted", 2 }
	err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1")
	if err == nil {
		t.Fatal("a limit that did not take hold must fail the deploy")
	}
	for _, c := range h.engine.appContainers("app-01") {
		if c.state == "running" {
			t.Errorf("%s still runs without its cap", c.name)
		}
	}
}

func TestTheLimiterRunsAgainWhenTheEngineRestartsTheAppItself(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := h.rt.ReapplyEgressLimits(ctx); err != nil {
		t.Fatal(err)
	}
	before := h.engine.countCalls("start excalibase-limit-")
	if err := h.rt.ReapplyEgressLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if h.engine.countCalls("start excalibase-limit-") != before {
		t.Error("an app that has not restarted is left alone")
	}
	h.engine.restartInPlace(h.engine.appContainers("app-01")[0].id)
	if err := h.rt.ReapplyEgressLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if h.engine.countCalls("start excalibase-limit-") != before+1 {
		t.Errorf("a restart by the engine's policy loses the qdisc; it must be set again: %v", h.engine.calls)
	}
}

func TestAContainerThatIsNotRunningIsNotShaped(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	app := h.engine.appContainers("app-01")[0]
	app.state = "exited"
	before := h.engine.countCalls("start excalibase-limit-")
	if err := h.rt.ReapplyEgressLimits(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h.engine.countCalls("start excalibase-limit-") != before {
		t.Error("a stopped container has no namespace to shape")
	}
}

func TestKeepEgressLimitedShapesARestartedAppWithinOneInterval(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { h.rt.KeepEgressLimited(ctx, time.Millisecond, func(error) {}); close(done) }()
	before := h.engine.countCalls("start excalibase-limit-")
	h.engine.restartInPlace(h.engine.appContainers("app-01")[0].id)
	deadline := time.Now().Add(2 * time.Second)
	for h.engine.countCalls("start excalibase-limit-") == before && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	cancel()
	<-done
	if h.engine.countCalls("start excalibase-limit-") == before {
		t.Error("the watcher never shaped the restarted app")
	}
}

func TestTheCapSurvivesAResizeThatRecreatesTheContainer(t *testing.T) {
	spec, err := specFromWorkload(mustWorkload(t, limitedOptions(config.PlanLimits{EgressBitsPerSecond: 750_000})))
	if err != nil {
		t.Fatal(err)
	}
	if spec.EgressBitsPerSecond != 750_000 {
		t.Fatalf("spec cap %d", spec.EgressBitsPerSecond)
	}
	h := newHarness(t, withLimiter)
	labels := h.rt.appLabels(spec, 0)
	back, _, err := specFromContainer(container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{HostConfig: &container.HostConfig{}}, Config: &container.Config{Labels: labels, Image: "busybox:1.37"}})
	if err != nil {
		t.Fatal(err)
	}
	if back.EgressBitsPerSecond != 750_000 {
		t.Errorf("a recreated container lost its cap: %d", back.EgressBitsPerSecond)
	}
}

func mustWorkload(t *testing.T, opts k8s.AppRenderOptions) *k8s.AppWorkload {
	t.Helper()
	return render(t, freeApp(), opts)
}

func TestALimiterImageAlreadyOnTheHostIsNotPulledAgain(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.EgressLimiterImage = "registry.local/limiter:1" })
	h.engine.pulled = append(h.engine.pulled, "registry.local/limiter:1")
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	if _, pulled := h.engine.pullAuth["registry.local/limiter:1"]; pulled {
		t.Error("an image the host holds, pinned by the operator, needs no registry")
	}
}

func TestALimiterImageNotOnTheHostIsPulledOnce(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.EgressLimiterImage = "registry.local/limiter:2" })
	for i, deploy := range []string{"dep-1", "dep-2"} {
		if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, deploy); err != nil {
			t.Fatalf("deploy %d: %v", i, err)
		}
	}
	n := 0
	for _, ref := range h.engine.pulled {
		if ref == "registry.local/limiter:2" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("pulled %d times", n)
	}
}

func TestAFailedLimiterSaysWhatTcPrinted(t *testing.T) {
	h := newHarness(t, withLimiter)
	h.engine.toolOutput = func([]string) (string, int) { return "Cannot find device eth9", 1 }
	err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1")
	if err == nil || !strings.Contains(err.Error(), "Cannot find device eth9") {
		t.Fatalf("the operator needs tc's own words, got %v", err)
	}
}
