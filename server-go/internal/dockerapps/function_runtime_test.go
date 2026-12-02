package dockerapps

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"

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
	if made.config.User != "1000" {
		t.Errorf("runs as %q", made.config.User)
	}
	assertFunctionRuntimeHardened(t, made)
	env := strings.Join(made.config.Env, "\n")
	for _, want := range []string{"RUNTIME_SECRET=s3cret", "ALLOWED_HOSTS=api.example.com:443", "EXCALIBASE_FUNCTIONS_V2=1"} {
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
	host, engine := functionRuntime(t, func(o *Options) { o.Egress = true })
	if err := host.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for name, net := range engine.networks {
		if strings.Contains(name, "-fn-") && net.options.Internal {
			t.Errorf("%s is internal although the operator gave egress", name)
		}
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
