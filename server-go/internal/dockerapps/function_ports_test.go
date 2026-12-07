package dockerapps

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

// EXC-965: a runtime with a route off the host is held by the host firewall to the TCP ports of its
// allowlist. Its network names its own bridge under the firewall's function wildcard and carries the ports.

// fencedEgress is the operator's egress on Docker, with the bundle's firewall guarding the bridges.
func fencedEgress(o *Options) { o.Egress, o.HostFirewall = true, true }

func TestARuntimeWithARouteIsOnItsFunctionBridgeAndCarriesItsAllowlistsPorts(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	spec := functionSpec()
	spec.AllowedHosts = []string{"api.example.com", "hooks.example.com:8443", "*.example.org:443"}
	if err := host.Ensure(context.Background(), functionScope, spec); err != nil {
		t.Fatal(err)
	}
	name := host.networkName(functionScope)
	options := engine.networks[name].options
	if got := options.Options[bridgeNameOption]; got != engineproxy.FunctionBridgeName(name, "443,8443") {
		t.Fatalf("bridge %q, want the function bridge %q", got, engineproxy.FunctionBridgeName(name, "443,8443"))
	}
	if got := options.Labels[engineproxy.FunctionEgressPortsLabel]; got != "443,8443" {
		t.Fatalf("ports label %q, want 443,8443", got)
	}
}

// With no route there is nothing to hold to a port, and no label to keep in step.
func TestAnInternalRuntimeCarriesNoPorts(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	spec := functionSpec()
	spec.AllowedHosts = nil
	if err := host.Ensure(context.Background(), functionScope, spec); err != nil {
		t.Fatal(err)
	}
	if labels := engine.networks[host.networkName(functionScope)].options.Labels; labels[engineproxy.FunctionEgressPortsLabel] != "" {
		t.Fatalf("an internal network carries ports: %v", labels)
	}
}

// An engine cannot change a network's labels: a new port remakes the network, and a function network an
// older release made on a project bridge, which no port rule covers, is remade on the function bridge.
func TestTheNetworkIsRemadeWhenItsPortsOrItsBridgeDiffer(t *testing.T) {
	host, engine := functionRuntime(t, fencedEgress)
	ctx := context.Background()
	name := host.networkName(functionScope)
	if err := host.Ensure(ctx, functionScope, functionSpec()); err != nil {
		t.Fatal(err)
	}
	wider := functionSpec()
	wider.AllowedHosts = []string{"api.example.com", "api.example.com:8443"}
	if err := host.Ensure(ctx, functionScope, wider); err != nil {
		t.Fatal(err)
	}
	if got := engine.networks[name].options.Labels[engineproxy.FunctionEgressPortsLabel]; got != "443,8443" {
		t.Fatalf("ports %q after the allowlist gained 8443", got)
	}
	if got := engine.networks[name].options.Options[bridgeNameOption]; got != engineproxy.FunctionBridgeName(name, "443,8443") {
		t.Fatalf("bridge %q after the allowlist gained 8443: a new allowlist must start on a new, closed bridge", got)
	}
	engine.networks[name].options.Options = FencedBridgeOptions(name)
	if err := host.Ensure(ctx, functionScope, wider); err != nil {
		t.Fatal(err)
	}
	if got := engine.networks[name].options.Options[bridgeNameOption]; got != engineproxy.FunctionBridgeName(name, "443,8443") {
		t.Fatalf("an older network's bridge %q was kept", got)
	}
	if runtimes := engine.functionsOn(name); len(runtimes) != 1 {
		t.Fatalf("runtimes on the remade network: %v", runtimes)
	}
}

// Fail closed: where no firewall of ours guards the bridge, nothing holds a runtime to its ports, so a
// runtime with a route is not made unless the operator accepted unguarded egress (APP_EGRESS_UNGUARDED).
func TestARuntimeWithARouteIsNotMadeWhereNoFirewallHoldsItsPorts(t *testing.T) {
	host, engine := functionRuntime(t, func(o *Options) { o.Egress = true })
	err := host.Ensure(context.Background(), functionScope, functionSpec())
	if !errors.Is(err, ErrFunctionPortsUnguarded) {
		t.Fatalf("Ensure = %v, want ErrFunctionPortsUnguarded", err)
	}
	if len(engine.created) != 0 || engine.networks[host.networkName(functionScope)] != nil {
		t.Fatalf("made %d runtimes and network %+v with no firewall", len(engine.created), engine.networks[host.networkName(functionScope)])
	}
	internal := functionSpec()
	internal.AllowedHosts = nil
	if err := host.Ensure(context.Background(), functionScope, internal); err != nil {
		t.Fatalf("a runtime with no route needs no firewall: %v", err)
	}
	// Podman's bridges are its own, under no wildcard of the firewall's.
	podman, _ := functionRuntime(t, func(o *Options) { o.Egress, o.HostFirewall, o.Isolate = true, true, true })
	if err := podman.Ensure(context.Background(), functionScope, functionSpec()); !errors.Is(err, ErrFunctionPortsUnguarded) {
		t.Fatalf("Ensure on Podman = %v, want ErrFunctionPortsUnguarded", err)
	}
	accepted, _ := functionRuntime(t, func(o *Options) { o.Egress, o.AcceptUnguardedEgress = true, true })
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if err := accepted.Ensure(context.Background(), functionScope, functionSpec()); err != nil {
		t.Fatalf("the operator accepted unguarded egress: %v", err)
	}
	if !strings.Contains(logged.String(), "WARN") || !strings.Contains(logged.String(), "APP_EGRESS_UNGUARDED") {
		t.Fatalf("a runtime ran without its port limit and nothing said so: %q", logged.String())
	}
}
