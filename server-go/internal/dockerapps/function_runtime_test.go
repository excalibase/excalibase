package dockerapps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	functionImage = "excalibase/deno-runtime@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	functionScope = "db-container-1"
	provisioning  = "excalibase-provisioning"
)

func functionRuntime(t *testing.T, mutate func(*Options)) (*FunctionRuntime, *fakeEngine) {
	t.Helper()
	h := newHarness(t, mutate)
	h.engine.addContainer("prov", provisioning, nil)
	host, err := NewFunctionRuntime(h.rt, FunctionRuntimeOptions{Sandbox: "runsc", Provisioning: provisioning})
	if err != nil {
		t.Fatalf("NewFunctionRuntime: %v", err)
	}
	return host, h.engine
}

func functionSpec() k8s.DenoRuntimeSpec {
	return k8s.DenoRuntimeSpec{Image: functionImage, RuntimeSecret: "s3cret", Tier: "FREE", AllowedHosts: []string{"api.example.com"}}
}

func TestFunctionRuntimeRefusesToRunWithoutGVisor(t *testing.T) {
	for name, tc := range map[string]struct {
		sandbox  string
		runtimes []string
	}{
		"none configured":          {sandbox: "", runtimes: []string{"runc", "runsc"}},
		"engine lacks the runtime": {sandbox: "runsc", runtimes: []string{"runc"}},
		"not a gVisor runtime":     {sandbox: "runc", runtimes: []string{"runc"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			engine := h.engine
			engine.runtimes = tc.runtimes
			host, err := NewFunctionRuntime(h.rt, FunctionRuntimeOptions{Sandbox: tc.sandbox, Provisioning: provisioning})
			if err != nil {
				t.Fatalf("construction must succeed so the install boots without gVisor: %v", err)
			}
			if err := host.RequireSandbox(context.Background()); !errors.Is(err, ErrNoFunctionSandbox) {
				t.Fatalf("RequireSandbox = %v, want ErrNoFunctionSandbox", err)
			}
			if err := host.Ensure(context.Background(), functionScope, functionSpec()); !errors.Is(err, ErrNoFunctionSandbox) {
				t.Fatalf("Ensure = %v, want ErrNoFunctionSandbox", err)
			}
			if len(engine.created) != 0 {
				t.Fatalf("a runtime was created without a sandbox: %v", engine.calls)
			}
		})
	}
}

// assertFunctionRuntimeHardened: no capabilities, no new privileges, limits, and the proxy's managed marks.
func assertFunctionRuntimeHardened(t *testing.T, made *fakeContainer) {
	t.Helper()
	if len(made.host.CapDrop) != 1 || made.host.CapDrop[0] != "ALL" || !strings.Contains(strings.Join(made.host.SecurityOpt, " "), "no-new-privileges") {
		t.Errorf("capabilities %v security %v", made.host.CapDrop, made.host.SecurityOpt)
	}
	if made.host.Memory == 0 || made.host.NanoCPUs == 0 || made.host.PidsLimit == nil {
		t.Errorf("limits missing: %+v", made.host.Resources)
	}
	if made.config.Labels[labelManaged] != "true" || !strings.HasPrefix(made.name, managedPrefix) {
		t.Errorf("not managed: %q %v", made.name, made.config.Labels)
	}
}

func TestFunctionRuntimeEnsureRunsTheProjectsRuntimeSandboxed(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.RequireSandbox(context.Background()); err != nil {
		t.Fatalf("RequireSandbox: %v", err)
	}
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(engine.created) != 1 {
		t.Fatalf("created %d containers, want 1: %v", len(engine.created), engine.calls)
	}
	made := engine.created[0]
	if made.host.Runtime != "runsc" || made.state != "running" {
		t.Errorf("runtime %q state %q, want runsc and running", made.host.Runtime, made.state)
	}
	if made.config.User != "1000:1000" {
		t.Errorf("runs as %q", made.config.User)
	}
	assertFunctionRuntimeHardened(t, made)
	env := strings.Join(made.config.Env, "\n")
	for _, want := range []string{"RUNTIME_SECRET_FILE=/run/secrets/runtime-secret", "ALLOWED_HOSTS=api.example.com:443", "EXCALIBASE_FUNCTIONS_V2=1"} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %q: %s", want, env)
		}
	}
	if got := host.URL(functionScope); got != "http://"+made.name+":8000" {
		t.Errorf("URL = %s", got)
	}
}

func TestFunctionRuntimeLivesOnItsOwnFencedNetworkWithProvisioning(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	netName := "excalibase-net-fn-" + shortHash(functionScope, 12)
	net := engine.networks[netName]
	if net == nil || !net.options.Internal {
		t.Fatalf("the runtime's network %q must exist and have no route off it: %+v", netName, net)
	}
	if want := host.apps.networkOptionsFor(netName, nil).Options; len(want) != len(net.options.Options) {
		t.Errorf("the network must be fenced like a project's: options %v, want %v", net.options.Options, want)
	}
	if !strings.Contains(strings.Join(engine.calls, "\n"), "connect "+netName+" "+provisioning) {
		t.Errorf("provisioning is not on the runtime's network: %v", engine.calls)
	}
}

func TestFunctionRuntimeNetworkHasEgressOnlyWhenTheOperatorGaveApps(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for name, net := range engine.networks {
		if strings.Contains(name, "-fn-") && net.options.Internal {
			t.Errorf("%s is internal although the operator gave egress", name)
		}
	}
}

// k8s opens an internet rule only for a project that has an allowlist (EXC-330): with none, a runtime
// reaches nothing off its network even where the operator gave apps egress. Platform hosts are reached
// through the edge there, so they open no internet rule either.
func TestFunctionRuntimeNetworkIsInternalUnlessTheProjectHasAnAllowlist(t *testing.T) {
	for name, tc := range map[string]struct {
		egress   bool
		hosts    []string
		platform []string
		internal bool
	}{
		"egress and an allowlist":        {true, []string{"api.example.com"}, nil, false},
		"egress and no allowlist":        {true, nil, nil, true},
		"egress and platform hosts only": {true, nil, []string{"api.excalibase.test"}, true},
		"no egress and an allowlist":     {false, []string{"api.example.com"}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			host, engine := functionRuntime(t, func(o *Options) { o.Egress, o.HostFirewall = tc.egress, true })
			spec := functionSpec()
			spec.AllowedHosts, spec.PlatformHosts = tc.hosts, tc.platform
			if err := host.Ensure(context.Background(), functionScope, spec); err != nil {
				t.Fatal(err)
			}
			if got := engine.networks[host.networkName(functionScope)].options.Internal; got != tc.internal {
				t.Fatalf("internal = %v, want %v", got, tc.internal)
			}
		})
	}
}

// An engine cannot change a network's options, so a project that gains or loses its allowlist gets a
// remade network, with provisioning back on it and the runtime on the new one.
func TestFunctionRuntimeNetworkIsRemadeWhenTheAllowlistAppearsOrGoes(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	ctx := context.Background()
	with, without := functionSpec(), functionSpec()
	without.AllowedHosts = nil
	netName := host.networkName(functionScope)
	for step, tc := range []struct {
		spec     k8s.DenoRuntimeSpec
		internal bool
	}{{with, false}, {without, true}, {with, false}} {
		if err := host.Ensure(ctx, functionScope, tc.spec); err != nil {
			t.Fatalf("step %d: %v", step, err)
		}
		net := engine.networks[netName]
		if net == nil || net.options.Internal != tc.internal {
			t.Fatalf("step %d: network %+v, want internal = %v", step, net, tc.internal)
		}
		if !slices.Contains(net.members, "prov") || len(net.members) != 2 {
			t.Fatalf("step %d: members %v, want provisioning and the runtime", step, net.members)
		}
	}
	if len(engine.created) != 3 {
		t.Fatalf("%d runtimes made, want one for each of the three allowlists", len(engine.created))
	}
}

// A network that cannot be remade must not take a runtime: it would sit on a route the project has no
// right to, and a network that cannot be read is not known to have the right one.
func TestFunctionRuntimeIsNotMadeOnANetworkWithTheWrongRouteOrOneThatCannotBeRead(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	ctx := context.Background()
	without := functionSpec()
	without.AllowedHosts = nil
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	engine.removeErr = errors.New("network is busy")
	if err := host.Ensure(ctx, functionScope, without); err == nil {
		t.Fatal("a network that cannot be remade was used")
	}
	for name, net := range engine.networks {
		if strings.Contains(name, "-fn-") && !net.options.Internal && len(engine.functionsOn(name)) > 0 {
			t.Fatalf("a runtime without an allowlist is on %s, which has a route off the host", name)
		}
	}
	engine.removeErr = nil
	engine.networkInspectErr = errors.New("engine unavailable")
	made := len(engine.created)
	if err := host.Ensure(ctx, functionScope, without); err == nil || len(engine.created) != made {
		t.Fatalf("a network that cannot be read took a runtime: err %v, %d made", err, len(engine.created)-made)
	}
}

// The runtime's own network is made like an internal project network where the engine can: with egress
// on for the host and no allowlist, still no address on the host.
func TestFunctionRuntimeWithoutAnAllowlistGetsNoAddressOnTheHostWhereTheEngineCanDoThat(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	host.apps.setHostIsolation(hostIsolation{gateway: true, isolated: true})
	spec := functionSpec()
	spec.AllowedHosts = nil
	if err := host.Ensure(context.Background(), functionScope, spec); err != nil {
		t.Fatal(err)
	}
	options := engine.networks[host.networkName(functionScope)].options
	if !options.Internal || options.Options[gatewayModeIPv4] != gatewayIsolated || options.Options[gatewayModeIPv6] != gatewayIsolated {
		t.Fatalf("network options %+v", options)
	}
}

// Everything that changes a project's runtime takes the project's lock, so a suspension, a start, a
// deletion or a cap cannot land between a remake's removal and its creation.
func TestChangesToAProjectsRuntimeWaitForTheProjectsLock(t *testing.T) {
	host, engine := functionRuntime(t, withLimiter)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func() error{
		"stop":   func() error { return host.stop(ctx, functionScope) },
		"start":  func() error { return host.start(ctx, functionScope) },
		"remove": func() error { return host.remove(ctx, functionScope) },
		"Ensure": func() error { return host.Ensure(ctx, functionScope, functionSpec()) },
	} {
		t.Run(name, func(t *testing.T) {
			release := host.lockScope(functionScope)
			// An Ensure that got past the lock would read the network first and fail at once.
			engine.mu.Lock()
			engine.networkInspectErr = errors.New("engine unavailable")
			engine.mu.Unlock()
			done := make(chan error, 1)
			go func() { done <- change() }()
			select {
			case <-done:
				release()
				t.Fatalf("%s ran while the project's lock was held", name)
			case <-time.After(50 * time.Millisecond):
			}
			engine.mu.Lock()
			engine.networkInspectErr = nil
			engine.mu.Unlock()
			release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Two Ensures for one project, one with an allowlist and one without, end with the network and the
// runtime of one of them, not a mix.
func TestConcurrentEnsuresLeaveTheNetworkAndTheRuntimeOfOneAllowlist(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	with, without := functionSpec(), functionSpec()
	without.AllowedHosts = nil
	var wg sync.WaitGroup
	for _, spec := range []k8s.DenoRuntimeSpec{with, without, with, without} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = host.Ensure(context.Background(), functionScope, spec)
		}()
	}
	wg.Wait()
	engine.mu.Lock()
	defer engine.mu.Unlock()
	net := engine.networks[host.networkName(functionScope)]
	var live []*fakeContainer
	for _, c := range engine.containers {
		if c.config.Labels[labelComponent] == componentFunctionRuntime {
			live = append(live, c)
		}
	}
	if net == nil || len(live) != 1 {
		t.Fatalf("network %v, %d runtimes", net, len(live))
	}
	hosts := strings.Contains(strings.Join(live[0].config.Env, " "), "ALLOWED_HOSTS=api.example.com")
	if hosts == net.options.Internal {
		t.Fatalf("the runtime's allowlist (%v) and its network (internal %v) disagree", hosts, net.options.Internal)
	}
}

func TestFunctionRuntimeRefusesAnUnpinnedImage(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	spec := functionSpec()
	spec.Image = "excalibase/deno-runtime:latest"
	if err := host.Ensure(context.Background(), functionScope, spec); err == nil {
		t.Fatal("a moving tag must be refused")
	}
	if len(engine.created) != 0 {
		t.Fatalf("created despite refusal: %v", engine.calls)
	}
}

func TestFunctionRuntimeRefusesARuntimeWithNoSecret(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	spec := functionSpec()
	spec.RuntimeSecret = ""
	if err := host.Ensure(context.Background(), functionScope, spec); err == nil || len(engine.created) != 0 {
		t.Fatalf("a runtime with no secret answers anyone on its network: err %v, created %d", err, len(engine.created))
	}
}

func TestFunctionRuntimeEnsureIsIdempotentAndFollowsTheAllowlist(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	spec := functionSpec()
	for i := 0; i < 2; i++ {
		if err := host.Ensure(ctx, functionScope, spec); err != nil {
			t.Fatalf("Ensure %d: %v", i, err)
		}
	}
	if len(engine.created) != 1 {
		t.Fatalf("an unchanged spec made %d containers", len(engine.created))
	}
	spec.AllowedHosts = []string{"other.example.com"}
	if err := host.Ensure(ctx, functionScope, spec); err != nil {
		t.Fatalf("Ensure changed: %v", err)
	}
	if len(engine.created) != 2 || !strings.Contains(strings.Join(engine.created[1].config.Env, "\n"), "ALLOWED_HOSTS=other.example.com:443") {
		t.Fatalf("a changed allowlist must replace the runtime: %v", engine.calls)
	}
	live := 0
	for _, c := range engine.containers {
		if strings.HasPrefix(c.name, managedPrefix+"fn-") {
			live++
		}
	}
	if live != 1 {
		t.Errorf("%d function runtimes live, want 1", live)
	}
}

func TestFunctionRuntimeReportsItsRollout(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if exists, err := host.Exists(ctx, functionScope); err != nil || exists {
		t.Fatalf("Exists before = %v, %v", exists, err)
	}
	if state, _ := host.Rollout(ctx, functionScope); state != k8s.DenoRuntimeAbsent {
		t.Fatalf("Rollout before = %v", state)
	}
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	if exists, _ := host.Exists(ctx, functionScope); !exists {
		t.Fatal("Exists after = false")
	}
	if state, _ := host.Rollout(ctx, functionScope); state != k8s.DenoRuntimeReady {
		t.Fatalf("Rollout running = %v", state)
	}
	engine.created[0].state = string(container.StateRestarting)
	if state, _ := host.Rollout(ctx, functionScope); state != k8s.DenoRuntimeRollingOut {
		t.Fatalf("Rollout restarting = %v", state)
	}
}

// An engine that cannot answer says nothing about the runtime: Exists must report the failure and
// never "absent", or a caller would skip a runtime that is there (reconcile) or admit a new one.
func TestFunctionRuntimeExistsSurfacesAnEngineError(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	engineDown := errors.New("engine unavailable")
	engine.inspectErr = engineDown
	if exists, err := host.Exists(ctx, functionScope); !errors.Is(err, engineDown) || exists {
		t.Fatalf("Exists with the engine down = %v, %v; want false and the engine's error", exists, err)
	}
	if _, err := host.Rollout(ctx, functionScope); !errors.Is(err, engineDown) {
		t.Fatalf("Rollout with the engine down: err = %v, want the engine's error", err)
	}
	if err := host.Ensure(ctx, functionScope, functionSpec()); !errors.Is(err, engineDown) {
		t.Fatalf("Ensure with the engine down: err = %v, want the engine's error", err)
	}
	if len(engine.created) != 1 {
		t.Fatalf("%d containers made, want the one from before", len(engine.created))
	}
}

func TestFunctionRuntimeSaysItCapsNoEgressBandwidth(t *testing.T) {
	host, _ := functionRuntime(t, nil)
	changed, err := host.ApplyCap(context.Background(), functionScope, 1_000_000)
	if err != nil || changed {
		t.Fatalf("ApplyCap = %v, %v; a single host runtime is not capped and must not claim it was", changed, err)
	}
}

func TestFunctionRuntimeNeedsItsSettings(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := NewFunctionRuntime(h.rt, FunctionRuntimeOptions{Sandbox: "runsc"}); err == nil {
		t.Error("no provisioning container: want an error")
	}
	if _, err := NewFunctionRuntime(nil, FunctionRuntimeOptions{Sandbox: "runsc", Provisioning: provisioning}); err == nil {
		t.Error("no app runtime: want an error")
	}
}

func TestWithdrawingAProjectStopsItsFunctionRuntimeAndRestartBringsItBack(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, testDB, functionSpec()); err != nil {
		t.Fatal(err)
	}
	if err := host.apps.WithdrawProjectWorkloads(ctx, testDB, k8s.WithdrawOptions{}); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	if state, _ := host.Rollout(ctx, testDB); state == k8s.DenoRuntimeReady {
		t.Fatalf("a withdrawn project's runtime still runs tenant code: %v", engine.calls)
	}
	if err := host.apps.RestartFunctionRuntime(ctx, testDB); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if state, _ := host.Rollout(ctx, testDB); state != k8s.DenoRuntimeReady {
		t.Fatalf("restart left the runtime %v", state)
	}
}

func TestRestartingAFunctionRuntimeThatWasNeverMadeIsNotAnError(t *testing.T) {
	host, _ := functionRuntime(t, nil)
	if err := host.apps.RestartFunctionRuntime(context.Background(), testDB); err != nil {
		t.Fatalf("restart with no runtime: %v", err)
	}
	if err := host.apps.WithdrawProjectWorkloads(context.Background(), testDB, k8s.WithdrawOptions{}); err != nil {
		t.Fatalf("withdraw with no runtime: %v", err)
	}
}

func TestTeardownRemovesTheFunctionRuntimeAndItsNetwork(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, testDB, functionSpec()); err != nil {
		t.Fatal(err)
	}
	netName := host.networkName(testDB)
	if err := host.apps.TeardownProject(ctx, testProject, testDB); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	if exists, _ := host.Exists(ctx, testDB); exists {
		t.Error("the deleted project's function runtime is still on the host")
	}
	if _, ok := engine.networks[netName]; ok {
		t.Error("the deleted project's function network is still on the host")
	}
	if err := host.apps.TeardownProject(ctx, testProject, testDB); err != nil {
		t.Fatalf("a second teardown: %v", err)
	}
}

func TestEnsureAttachesProvisioningAgainAfterItsContainerWasRecreated(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	if err := engine.NetworkDisconnect(ctx, host.networkName(functionScope), provisioning, true); err != nil {
		t.Fatal(err)
	}
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(engine.networks[host.networkName(functionScope)].members, "prov") {
		t.Fatalf("provisioning cannot reach the runtime: %v", engine.calls)
	}
}

func TestFunctionRuntimeIsReplacedWhenItsImageOrSecretChanges(t *testing.T) {
	for name, change := range map[string]func(*k8s.DenoRuntimeSpec){
		"image":  func(s *k8s.DenoRuntimeSpec) { s.Image = strings.Replace(s.Image, "0123", "4567", 1) },
		"secret": func(s *k8s.DenoRuntimeSpec) { s.RuntimeSecret = "rotated" },
		"tier":   func(s *k8s.DenoRuntimeSpec) { s.Tier = "PRO" },
	} {
		t.Run(name, func(t *testing.T) {
			host, engine := functionRuntime(t, nil)
			spec := functionSpec()
			if err := host.Ensure(context.Background(), functionScope, spec); err != nil {
				t.Fatal(err)
			}
			change(&spec)
			if err := host.Ensure(context.Background(), functionScope, spec); err != nil {
				t.Fatal(err)
			}
			if len(engine.created) != 2 {
				t.Fatalf("a changed %s must replace the runtime: %v", name, engine.calls)
			}
		})
	}
}

func TestEnsureStartsAgainARuntimeThatStoppedWithTheSameConfig(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	engine.created[0].state = "exited"
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	if state, _ := host.Rollout(ctx, functionScope); state != k8s.DenoRuntimeReady {
		t.Fatalf("a stopped runtime stayed %v", state)
	}
}

func TestFunctionRuntimeRunsAsTheClusterUserAndGroupWithSwapEqualToMemory(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	made := engine.created[0]
	if made.config.User != "1000:1000" {
		t.Errorf("runs as %q, want 1000:1000", made.config.User)
	}
	if made.host.MemorySwap != made.host.Memory {
		t.Errorf("swap %d, memory %d: swap must equal memory", made.host.MemorySwap, made.host.Memory)
	}
}

// functionsOn are the function runtimes on a network.
func (e *fakeEngine) functionsOn(network string) []*fakeContainer {
	var out []*fakeContainer
	for _, c := range e.containers {
		if c.config.Labels[labelComponent] == componentFunctionRuntime && slices.Contains(c.networks, network) {
			out = append(out, c)
		}
	}
	return out
}

// A single host's runtime made by a release that did not name the limits in its configuration is replaced at the next
// ensure, once, and gets the limit its plan has now (EXC-1318).
func TestFunctionRuntimeMadeWithAnotherMemoryLimitIsReplacedOnce(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx, spec := context.Background(), functionSpec()
	if err := host.Ensure(ctx, functionScope, spec); err != nil {
		t.Fatal(err)
	}
	// What the older release wrote: the same spec, no limits.
	older := sha256.Sum256([]byte(fmt.Sprint("file|", spec.Image, "|", spec.RuntimeSecret, "|", spec.Tier, "|", spec.ProvisioningURL, "|",
		edgefn.EgressEnvValue(edgefn.MergeEgressHosts(spec.AllowedHosts, spec.PlatformHosts)))))
	engine.created[0].config.Labels[labelFunctionConfig] = hex.EncodeToString(older[:8])
	engine.created[0].host.Memory = 128 << 20
	for i := 0; i < 2; i++ {
		if err := host.Ensure(ctx, functionScope, spec); err != nil {
			t.Fatal(err)
		}
	}
	if len(engine.created) != 2 {
		t.Fatalf("want the old runtime replaced once, got %d containers: %v", len(engine.created), engine.calls)
	}
	if _, want := k8s.DenoTierLimits("FREE"); engine.created[1].host.Memory != want {
		t.Fatalf("memory = %d, want %d", engine.created[1].host.Memory, want)
	}
}

// An engine on a host with no memory cgroup drops the limit and keeps 0. The runtime made there is the one asked for:
// replacing it at every ensure would cut running calls for ever (EXC-1318).
func TestFunctionRuntimeOnAnEngineThatKeepsNoMemoryLimitIsNotReplacedAgain(t *testing.T) {
	host, engine := functionRuntime(t, nil)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
			t.Fatal(err)
		}
		for _, made := range engine.created {
			made.host.Memory = 0
		}
	}
	if len(engine.created) != 1 {
		t.Fatalf("want one runtime for five ensures, got %d: %v", len(engine.created), engine.calls)
	}
}
