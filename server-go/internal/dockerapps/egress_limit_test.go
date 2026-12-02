package dockerapps

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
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
	shaped := h.engine.theLimiterCreated()
	if shaped == nil {
		t.Fatalf("no limiter ran: %v", h.engine.calls)
	}
	assertLimiterIsLockedDownIn(t, shaped, apps[0].id)
	assertLimiterSetsTheCap(t, shaped)
	if len(h.engine.limiters()) != 0 {
		t.Error("the limiter is removed once it has run")
	}
	ran := slices.IndexFunc(h.engine.calls, func(c string) bool { return strings.HasPrefix(c, "start excalibase-limit-") })
	started := slices.IndexFunc(h.engine.calls, func(c string) bool { return strings.HasPrefix(c, "start excalibase-app-") })
	if started < 0 || ran < started {
		t.Errorf("the limiter runs after the app starts: %v", h.engine.calls)
	}
}

func (e *fakeEngine) theLimiterCreated() *fakeContainer {
	var found *fakeContainer
	for _, c := range e.created {
		if c.config.Labels[labelComponent] == componentEgressLimiter {
			found = c
		}
	}
	return found
}

func assertLimiterIsLockedDownIn(t *testing.T, shaped *fakeContainer, appID string) {
	t.Helper()
	if shaped.config.Image != testLimiterImage {
		t.Errorf("image %q", shaped.config.Image)
	}
	if got := string(shaped.host.NetworkMode); got != "container:"+appID {
		t.Errorf("the limiter must share the app's network namespace, not the host's: %q", got)
	}
	if !slices.Equal(shaped.host.CapAdd, []string{"NET_ADMIN"}) || !slices.Equal(shaped.host.CapDrop, []string{"ALL"}) {
		t.Errorf("caps add %v drop %v", shaped.host.CapAdd, shaped.host.CapDrop)
	}
	if !shaped.host.ReadonlyRootfs || !slices.Contains(shaped.host.SecurityOpt, "no-new-privileges") || shaped.host.Privileged {
		t.Errorf("the limiter must be locked down: %+v", shaped.host)
	}
}

func assertLimiterSetsTheCap(t *testing.T, shaped *fakeContainer) {
	t.Helper()
	command := strings.Join(append(slices.Clone(shaped.config.Entrypoint), shaped.config.Cmd...), " ")
	for _, want := range []string{"tc", "qdisc", "replace", "dev eth0", "root", "tbf", "rate 1000000bit", "burst 32kbit"} {
		if !strings.Contains(command, want) {
			t.Errorf("limiter command %q lacks %q", command, want)
		}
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

func TestShapingTheSameContainerAtOnceNeverCollidesOnTheHelpersName(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	id := h.engine.appContainers("app-01")[0].id
	// The helper runs long enough for every other shape of the container to try its create meanwhile.
	h.engine.toolOutput = func([]string) (string, int) { time.Sleep(20 * time.Millisecond); return "", 0 }
	errs := make(chan error, 12)
	for range cap(errs) {
		go func() { errs <- h.rt.shape(context.Background(), id, 1_000_000) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatalf("a start-time shape and the watcher met: %v", err)
		}
	}
}

func TestALimiterLeftByACrashedShapeIsClearedBeforeTheNextOne(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	id := h.engine.appContainers("app-01")[0].id
	_, err := h.engine.ContainerCreate(context.Background(), &container.Config{Image: testLimiterImage},
		&container.HostConfig{}, &network.NetworkingConfig{}, nil, limiterName(id))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.rt.shape(context.Background(), id, 1_000_000); err != nil {
		t.Fatalf("a leftover helper of the same name blocks every later shape: %v", err)
	}
}

func TestTheWatcherStopsAnAppItCannotShapeAfterTheEngineRestartedIt(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	app := h.engine.appContainers("app-01")[0]
	h.engine.restartInPlace(app.id)
	h.engine.toolOutput = func([]string) (string, int) { return "RTNETLINK answers: no", 2 }
	if err := h.rt.ReapplyEgressLimits(context.Background()); err == nil {
		t.Error("the failure is reported")
	}
	if app.state == "running" {
		t.Error("an app that cannot be capped must not keep serving uncapped")
	}
}

func TestTheBucketGrowsWithTheRateSoACapAboveTenMbitHolds(t *testing.T) {
	for rate, want := range map[int64]string{
		1_000_000:     "32kbit",
		10_000_000:    "40kbit",
		100_000_000:   "400kbit",
		1_000_000_000: "4000kbit",
	} {
		args := strings.Join(limiterCommand(rate), " ")
		if !strings.Contains(args, "burst "+want+" ") {
			t.Errorf("rate %d: %s, want burst %s", rate, args, want)
		}
	}
}

func TestTheLimiterCarriesTheComponentLabelAndNoEnvironment(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.engine.created {
		if c.config.Labels[labelComponent] == componentEgressLimiter && (len(c.config.Env) != 0 || c.config.WorkingDir != "") {
			t.Errorf("limiter config %+v", c.config)
		}
	}
}

func TestAppliedLimitsReadTheCapOnTheContainersAndTheRoutesWebSocketRule(t *testing.T) {
	h := newHarness(t, withLimiter)
	app := freeApp()
	if _, known, err := h.rt.AppliedLimits(context.Background(), testDB, app); err != nil || known {
		t.Fatalf("nothing deployed: known %v, %v", known, err)
	}
	limits := config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true}
	if err := h.deployLimited(limits, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	got, known, err := h.rt.AppliedLimits(context.Background(), testDB, app)
	if err != nil || !known || got != limits {
		t.Errorf("limits %+v known %v err %v, want %+v", got, known, err, limits)
	}
}

// A plan change restarts the app's container from its own spec under the new cap: same image, same
// deploy, no pull, and the route's WebSocket rule follows.
func TestApplyAppLimitsRestartsTheContainerUnderTheNewCapWithNoDeploy(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	pullsBefore := slices.IndexFunc(h.engine.calls, func(c string) bool { return strings.HasPrefix(c, "pull") })
	before := h.engine.appContainers("app-01")[0]

	if err := h.rt.ApplyAppLimits(context.Background(), testDB, freeApp(), config.PlanLimits{}, k8s.AppRouteOptions{}); err != nil {
		t.Fatalf("lift: %v", err)
	}
	after := h.engine.appContainers("app-01")
	if len(after) != 1 || after[0].id == before.id {
		t.Fatalf("the container must be replaced, once: %d", len(after))
	}
	if _, capped := after[0].config.Labels[labelEgressBPS]; capped {
		t.Errorf("an upgrade must lift the cap label: %v", after[0].config.Labels)
	}
	if after[0].config.Labels[labelDeploy] != "dep-1" || after[0].config.Image != before.config.Image {
		t.Errorf("same spec, same deploy: %v", after[0].config.Labels)
	}
	if slices.IndexFunc(h.engine.calls, func(c string) bool { return strings.HasPrefix(c, "pull") }) != pullsBefore {
		t.Errorf("no image may be pulled: %v", h.engine.calls)
	}
	if strings.Contains(h.route(), "WebSockets are not available") {
		t.Errorf("the route must stop refusing upgrades: %s", h.route())
	}
	got, known, err := h.rt.AppliedLimits(context.Background(), testDB, freeApp())
	if err != nil || !known || got != (config.PlanLimits{}) {
		t.Errorf("applied %+v known %v err %v", got, known, err)
	}

	limits := config.PlanLimits{EgressBitsPerSecond: 500_000, DenyWebSocket: true}
	if err := h.rt.ApplyAppLimits(context.Background(), testDB, freeApp(), limits, k8s.AppRouteOptions{}); err != nil {
		t.Fatalf("cap: %v", err)
	}
	if got, _, _ := h.rt.AppliedLimits(context.Background(), testDB, freeApp()); got != limits {
		t.Errorf("a downgrade must cap: %+v", got)
	}
	if !strings.Contains(h.route(), "WebSockets are not available") {
		t.Errorf("the route must refuse upgrades again: %s", h.route())
	}
}

func TestApplyAppLimitsRefusesACapItCannotHold(t *testing.T) {
	h := newHarness(t, nil)
	h.deploy(freeApp(), "dep-1")
	before := h.engine.appContainers("app-01")[0].id
	err := h.rt.ApplyAppLimits(context.Background(), testDB, freeApp(), config.PlanLimits{EgressBitsPerSecond: 1_000_000}, k8s.AppRouteOptions{})
	if !errors.Is(err, ErrEgressLimiterUnavailable) {
		t.Fatalf("err = %v, want ErrEgressLimiterUnavailable", err)
	}
	if now := h.engine.appContainers("app-01"); len(now) != 1 || now[0].id != before {
		t.Errorf("a refused cap must leave the running container as it was: %+v", now)
	}
}

func (h *harness) deployReplicas(limits config.PlanLimits, replicas int) {
	h.t.Helper()
	app := freeApp()
	app.Tier, app.Replicas = domain.Standard, replicas
	opts := limitedOptions(limits)
	opts.DeployID = "dep-1"
	workload, err := k8s.RenderAppWorkload(testDB, app, stubResolver{}, opts)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.rt.ApplyAppWorkload(context.Background(), testDB, workload); err != nil {
		h.t.Fatal(err)
	}
	h.waitServing("dep-1")
}

// A container already under the plan's cap is not restarted.
func TestApplyAppLimitsLeavesAContainerAlreadyUnderTheCapAlone(t *testing.T) {
	h := newHarness(t, withLimiter)
	limits := config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true}
	if err := h.deployLimited(limits, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	before := h.engine.appContainers("app-01")[0].id
	callsBefore := len(h.engine.calls)
	if err := h.rt.ApplyAppLimits(context.Background(), testDB, freeApp(), limits, k8s.AppRouteOptions{}); err != nil {
		t.Fatal(err)
	}
	if now := h.engine.appContainers("app-01"); len(now) != 1 || now[0].id != before {
		t.Errorf("the container was replaced though its cap matched: %+v", now)
	}
	for _, call := range h.engine.calls[callsBefore:] {
		if strings.HasPrefix(call, "stop") || strings.HasPrefix(call, "remove") {
			t.Errorf("nothing may be stopped or removed: %v", h.engine.calls[callsBefore:])
		}
	}
}

// Replicas under different caps are one app out of step: it is reported as such and reconciled.
func TestAReplicaLeftUnderAnotherCapIsReconciled(t *testing.T) {
	h := newHarness(t, withLimiter)
	limits := config.PlanLimits{EgressBitsPerSecond: 1_000_000}
	h.deployReplicas(limits, 2)
	apps := h.engine.appContainers("app-01")
	if len(apps) != 2 {
		t.Fatalf("want two replicas: %d", len(apps))
	}
	// One replica was already moved to a paid plan's no cap before the change stopped.
	delete(apps[1].config.Labels, labelEgressBPS)
	got, known, err := h.rt.AppliedLimits(context.Background(), testDB, freeApp())
	if err != nil || !known || got == limits {
		t.Fatalf("half-applied app reported as %+v (known %v, %v)", got, known, err)
	}
	if err := h.rt.ApplyAppLimits(context.Background(), testDB, freeApp(), limits, k8s.AppRouteOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range h.engine.appContainers("app-01") {
		if c.config.Labels[labelEgressBPS] != "1000000" {
			t.Errorf("a replica kept the wrong cap: %v", c.config.Labels)
		}
	}
	if got, _, _ := h.rt.AppliedLimits(context.Background(), testDB, freeApp()); got != limits {
		t.Errorf("after the change: %+v", got)
	}
}

func TestApplyAppLimitsRefusesAnotherProjectsNamespace(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.rt.ApplyAppLimits(context.Background(), "not-this-project", freeApp(), config.PlanLimits{}, k8s.AppRouteOptions{}); err == nil {
		t.Error("an unknown namespace must be refused")
	}
	if _, _, err := h.rt.AppliedLimits(context.Background(), "not-this-project", freeApp()); err == nil {
		t.Error("an unknown namespace must be refused when reading too")
	}
}

// A container that is not running is replaced under the new cap and left stopped, as it was.
func TestApplyAppLimitsLeavesAStoppedContainerStopped(t *testing.T) {
	h := newHarness(t, withLimiter)
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	h.engine.mu.Lock()
	h.engine.appContainers0()[0].state = "exited"
	h.engine.mu.Unlock()
	if err := h.rt.ApplyAppLimits(context.Background(), testDB, freeApp(), config.PlanLimits{}, k8s.AppRouteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := h.engine.appContainers("app-01")
	if len(now) != 1 || now[0].state == "running" {
		t.Errorf("the replaced container must stay stopped: %+v", now)
	}
	if _, capped := now[0].config.Labels[labelEgressBPS]; capped {
		t.Errorf("the replacement must carry the new cap: %v", now[0].config.Labels)
	}
}

func TestTheLiveDeployOfASingleHostAppIsTheOneItsContainersRun(t *testing.T) {
	h := newHarness(t, withLimiter)
	app := freeApp()
	if id, err := h.rt.LiveAppDeploy(context.Background(), testDB, app); err != nil || id != "" {
		t.Fatalf("nothing deployed: %q %v", id, err)
	}
	if err := h.deployLimited(config.PlanLimits{EgressBitsPerSecond: 1_000_000}, "dep-1"); err != nil {
		t.Fatal(err)
	}
	h.waitServing("dep-1")
	if id, err := h.rt.LiveAppDeploy(context.Background(), testDB, app); err != nil || id != "dep-1" {
		t.Errorf("live deploy %q %v", id, err)
	}
}
