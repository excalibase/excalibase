package dockerapps

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const functionCap = int64(1_000_000)

func cappedSpec(bits int64) k8s.DenoRuntimeSpec {
	spec := functionSpec()
	spec.EgressBitsPerSecond = bits
	return spec
}

func (e *fakeEngine) functionRuntimes() []*fakeContainer {
	var out []*fakeContainer
	for _, c := range e.containers {
		if c.config.Labels[labelComponent] == componentFunctionRuntime {
			out = append(out, c)
		}
	}
	return out
}

func onlyFunctionRuntime(t *testing.T, engine *fakeEngine) *fakeContainer {
	t.Helper()
	runtimes := engine.functionRuntimes()
	if len(runtimes) != 1 {
		t.Fatalf("%d function runtimes live, want 1: %v", len(runtimes), engine.calls)
	}
	return runtimes[0]
}

// The plan's outbound cap (EXC-899) reaches a single-host function runtime the way it reaches an app:
// a tbf qdisc set from a helper in the runtime's network namespace once the runtime is up.
func TestAFunctionRuntimeIsCappedInItsOwnNetworkNamespaceOnceStarted(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	runtime := onlyFunctionRuntime(t, engine)
	if runtime.config.Labels[labelEgressBPS] != strconv.FormatInt(functionCap, 10) {
		t.Fatalf("labels %v lack the cap", runtime.config.Labels)
	}
	shaped := engine.theLimiterCreated()
	if shaped == nil {
		t.Fatalf("no limiter ran: %v", engine.calls)
	}
	assertLimiterIsLockedDownIn(t, shaped, runtime.id)
	assertLimiterSetsTheCap(t, shaped)
	if len(engine.limiters()) != 0 {
		t.Error("the limiter is removed once it has run")
	}
	ran := slices.IndexFunc(engine.calls, func(c string) bool { return strings.HasPrefix(c, "start excalibase-limit-") })
	started := slices.IndexFunc(engine.calls, func(c string) bool { return c == "start "+runtime.name })
	if started < 0 || ran < started {
		t.Errorf("the limiter runs after the runtime starts: %v", engine.calls)
	}
}

func TestAFunctionRuntimeWithoutACapStartsNoLimiter(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(0)); err != nil {
		t.Fatal(err)
	}
	if _, capped := onlyFunctionRuntime(t, engine).config.Labels[labelEgressBPS]; capped || engine.theLimiterCreated() != nil {
		t.Errorf("an uncapped runtime touched the limiter: %v", engine.calls)
	}
}

// A runtime that must be capped where nothing can cap it is not made: it would run without its plan's limit.
func TestAFunctionRuntimeThatMustBeCappedIsRefusedWhereNoLimiterIsConfigured(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(functionCap)); !errors.Is(err, ErrEgressLimiterUnavailable) {
		t.Fatalf("err = %v, want ErrEgressLimiterUnavailable", err)
	}
	if len(engine.functionRuntimes()) != 0 {
		t.Errorf("a runtime was created anyway: %v", engine.calls)
	}
}

func TestAFunctionRuntimeThatCannotBeCappedIsStopped(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	engine.toolOutput = func([]string) (string, int) { return "RTNETLINK answers: no", 2 }
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(functionCap)); err == nil {
		t.Fatal("a failed cap is reported")
	}
	if runtime := onlyFunctionRuntime(t, engine); runtime.state == "running" {
		t.Error("a runtime that cannot be capped must not keep serving uncapped")
	}
}

func TestApplyCapWithTheSameCapLeavesTheRuntimeAlone(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	oldID := onlyFunctionRuntime(t, engine).id
	if changed, err := host.ApplyCap(ctx, functionScope, functionCap); err != nil || changed {
		t.Fatalf("the same cap: changed = %v, %v", changed, err)
	}
	if onlyFunctionRuntime(t, engine).id != oldID {
		t.Fatal("an unchanged cap must leave the runtime alone")
	}
}

func TestApplyCapChangesTheCapByReplacingTheRuntimeWithTheSameConfiguration(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	before := onlyFunctionRuntime(t, engine)
	oldID, config, secretMounts := before.id, before.config.Labels[labelFunctionConfig], slices.Clone(before.host.Mounts)
	changed, err := host.ApplyCap(ctx, functionScope, 2*functionCap)
	if err != nil || !changed {
		t.Fatalf("a new cap: changed = %v, %v", changed, err)
	}
	after := onlyFunctionRuntime(t, engine)
	if after.id == oldID || after.name != before.name || after.state != "running" {
		t.Fatalf("the runtime is not replaced in place: %+v", after)
	}
	if after.config.Labels[labelEgressBPS] != strconv.FormatInt(2*functionCap, 10) || after.config.Labels[labelFunctionConfig] != config {
		t.Errorf("labels %v: want the new cap and the same configuration", after.config.Labels)
	}
	if !slices.Equal(after.host.Mounts, secretMounts) || !slices.Contains(after.config.Env, "RUNTIME_SECRET_FILE="+functionSecretFile) || after.host.Runtime != "runsc" || !slices.Equal(after.networks, []string{host.networkName(functionScope)}) {
		t.Errorf("the replacement lost its secret mount, sandbox or network: env %v, runtime %q, networks %v", after.config.Env, after.host.Runtime, after.networks)
	}
	assertCapSet(t, engine, 2*functionCap)
}

func secretEnvOf(runtime *fakeContainer) string {
	for _, env := range runtime.config.Env {
		if strings.HasPrefix(env, "RUNTIME_SECRET=") {
			return env
		}
	}
	return ""
}

func assertCapSet(t *testing.T, engine *fakeEngine, bitsPerSecond int64) {
	t.Helper()
	command := strings.Join(limiterCommand(bitsPerSecond), " ")
	if shaped := engine.theLimiterCreated(); shaped == nil || !strings.Contains(strings.Join(append(slices.Clone(shaped.config.Entrypoint), shaped.config.Cmd...), " "), command) {
		t.Errorf("the new cap is not set: %v", engine.calls)
	}
}

func TestApplyCapRemovingTheCapReplacesTheRuntimeWithoutTheLabel(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	if changed, err := host.ApplyCap(ctx, functionScope, 0); err != nil || !changed {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	if _, capped := onlyFunctionRuntime(t, engine).config.Labels[labelEgressBPS]; capped {
		t.Error("the replacement still carries a cap")
	}
}

func TestApplyCapOnARuntimeThatDoesNotExistChangesNothing(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	if changed, err := host.ApplyCap(context.Background(), functionScope, functionCap); err != nil || changed || len(engine.functionRuntimes()) != 0 {
		t.Fatalf("changed = %v, %v, runtimes %d", changed, err, len(engine.functionRuntimes()))
	}
}

// A cap that cannot be enforced leaves the live runtime as it was: the answer is an error, not a runtime lost.
func TestApplyCapWithNoLimiterLeavesTheRuntimeAndSaysSo(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(0)); err != nil {
		t.Fatal(err)
	}
	id := onlyFunctionRuntime(t, engine).id
	if _, err := host.ApplyCap(context.Background(), functionScope, functionCap); !errors.Is(err, ErrEgressLimiterUnavailable) {
		t.Fatalf("err = %v, want ErrEgressLimiterUnavailable", err)
	}
	if onlyFunctionRuntime(t, engine).id != id {
		t.Error("the runtime was replaced although the cap could not be set")
	}
}

// Ensure brings an existing runtime to the plan's cap too: the spec carries it, and a runtime made under
// another cap is the same configuration otherwise.
func TestEnsureReplacesARuntimeWhoseCapDiffersFromThePlans(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	id := onlyFunctionRuntime(t, engine).id
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil || onlyFunctionRuntime(t, engine).id != id {
		t.Fatalf("an unchanged cap replaced the runtime: %v", err)
	}
	if err := host.Ensure(ctx, functionScope, cappedSpec(3*functionCap)); err != nil {
		t.Fatal(err)
	}
	if got := onlyFunctionRuntime(t, engine); got.id == id || got.config.Labels[labelEgressBPS] != strconv.FormatInt(3*functionCap, 10) {
		t.Fatalf("the runtime keeps its old cap: %v", got.config.Labels)
	}
}

// The engine restarts a runtime by its own policy; the watcher caps it again, and stops one it cannot cap.
func TestTheWatcherCapsAFunctionRuntimeTheEngineRestarted(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	if err := host.Ensure(context.Background(), functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	runtime := onlyFunctionRuntime(t, engine)
	shapes := func() int { return strings.Count(strings.Join(engine.calls, "\n"), "start excalibase-limit-") }
	before := shapes()
	engine.restartInPlace(runtime.id)
	if err := host.apps.ReapplyEgressLimits(context.Background()); err != nil {
		t.Fatal(err)
	}
	if shapes() != before+1 {
		t.Fatalf("the restarted runtime was not capped again: %v", engine.calls)
	}
	engine.restartInPlace(runtime.id)
	engine.toolOutput = func([]string) (string, int) { return "RTNETLINK answers: no", 2 }
	if err := host.apps.ReapplyEgressLimits(context.Background()); err == nil || runtime.state == "running" {
		t.Errorf("a runtime that cannot be capped must stop: err %v, state %s", err, runtime.state)
	}
}

// A suspended project's runtime stays stopped when its cap changes, and is capped when it comes back.
func TestApplyCapKeepsAStoppedRuntimeStoppedAndCapsItWhenItStarts(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	if err := host.stop(ctx, functionScope); err != nil {
		t.Fatal(err)
	}
	if changed, err := host.ApplyCap(ctx, functionScope, 2*functionCap); err != nil || !changed {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	runtime := onlyFunctionRuntime(t, engine)
	if runtime.state == "running" || runtime.host.RestartPolicy.Name != container.RestartPolicyDisabled {
		t.Fatalf("a stopped runtime came back by a cap change: state %s, restart %q", runtime.state, runtime.host.RestartPolicy.Name)
	}
	before := strings.Count(strings.Join(engine.calls, "\n"), "start excalibase-limit-")
	if err := host.start(ctx, functionScope); err != nil {
		t.Fatal(err)
	}
	runtime = onlyFunctionRuntime(t, engine)
	if got := strings.Count(strings.Join(engine.calls, "\n"), "start excalibase-limit-"); got != before+1 || runtime.state != "running" ||
		runtime.host.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Fatalf("the runtime that came back is not capped: state %s, %v", runtime.state, engine.calls)
	}
}

// The replacement is built as create builds it: the proxy admits it, and it keeps the limits and hardening.
func TestApplyCapReplacementPassesTheProxyAndKeepsTheHardening(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	before := onlyFunctionRuntime(t, engine)
	limits, user := before.host.Resources, before.config.User
	if _, err := host.ApplyCap(ctx, functionScope, 2*functionCap); err != nil {
		t.Fatal(err)
	}
	after := onlyFunctionRuntime(t, engine)
	body, err := json.Marshal(struct {
		*container.Config
		HostConfig       *container.HostConfig
		NetworkingConfig *network.NetworkingConfig
	}{&after.config, &after.host, &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{host.networkName(functionScope): {}}}})
	if err != nil {
		t.Fatal(err)
	}
	policy := engineproxy.Policy{
		ManagedLabel: labelManaged, NetworkPrefix: "excalibase-net-", VolumePrefix: "excalibase-vol-",
		Runtimes: []string{"runsc"}, ContainerPrefix: "excalibase-",
	}
	if err := policy.CheckCreate(after.name, body); err != nil {
		t.Fatalf("the proxy refuses the replacement: %v", err)
	}
	if after.host.Resources.Memory != limits.Memory || after.host.Resources.NanoCPUs != limits.NanoCPUs || *after.host.Resources.PidsLimit != *limits.PidsLimit ||
		after.config.User != user || !slices.Equal(after.host.CapDrop, []string{"ALL"}) || !slices.Contains(after.host.SecurityOpt, noNewPrivileges) ||
		after.host.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Errorf("the replacement lost a limit or a hardening: %+v %+v", after.host, after.config)
	}
}

// A runtime removed while it is capped is an error, not "never made".
func TestStartSaysSoWhenTheCapCannotBeSet(t *testing.T) {
	host, _ := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, cappedSpec(functionCap)); err != nil {
		t.Fatal(err)
	}
	if err := host.stop(ctx, functionScope); err != nil {
		t.Fatal(err)
	}
	host.apps.opts.EgressLimiterImage = "missing:1"
	if err := host.start(ctx, functionScope); err == nil {
		t.Fatal("a start that could not cap the runtime reported success")
	}
}
