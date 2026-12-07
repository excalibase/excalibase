package dockerapps

import (
	"errors"
	"log"

	"github.com/docker/docker/api/types/network"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ErrFunctionPortsUnguarded: a runtime with a route off the host where no firewall of ours holds it to its
// allowlist's ports. It is not made: under gVisor its own permissions would be the only per-port limit (EXC-965).
var ErrFunctionPortsUnguarded = errors.New("no host firewall holds the function runtime to its allowlist's ports " +
	"(HOST_FIREWALL=off); turn the firewall on, or set APP_EGRESS_UNGUARDED=accept to run it this way knowingly")

// functionNetwork is what a runtime's network must be: internal, or with a route and the TCP ports the
// host firewall holds it to, as the cluster's NetworkPolicy does.
type functionNetwork struct {
	internal bool
	ports    string
}

func (f *FunctionRuntime) wantNetwork(spec k8s.DenoRuntimeSpec) functionNetwork {
	if f.wantInternal(spec) {
		return functionNetwork{internal: true}
	}
	return functionNetwork{ports: engineproxy.FormatEgressPorts(edgefn.EgressHostPorts(edgefn.MergeEgressHosts(spec.AllowedHosts)))}
}

// requirePortFence fails closed: a route needs the bundle's firewall on a bridge it names, or the operator's yes.
func (f *FunctionRuntime) requirePortFence(want functionNetwork) error {
	opts := f.apps.opts
	if want.internal || (opts.HostFirewall && !opts.Isolate) {
		return nil
	}
	if !opts.AcceptUnguardedEgress {
		return ErrFunctionPortsUnguarded
	}
	log.Printf("WARN: function runtime with a route and no host firewall: it may reach any port, not only %s (APP_EGRESS_UNGUARDED=accept)", want.ports)
	return nil
}

// functionNetworkOptions builds the network as a project's is fenced, on the function bridge where a
// bridge is named, with the ports for the firewall on one with a route.
func (f *FunctionRuntime) functionNetworkOptions(name string, want functionNetwork) network.CreateOptions {
	labels := map[string]string{labelManaged: "true", labelComponent: componentFunctionRuntime}
	if want.ports != "" {
		labels[engineproxy.FunctionEgressPortsLabel] = want.ports
	}
	options := f.apps.networkOptionsFor(name, labels)
	options.Internal = want.internal
	_, named := options.Options[bridgeNameOption]
	if want.internal && f.apps.opts.Egress && f.apps.hostIsolation().gateway {
		// Egress is on for the host, not for this runtime: where the engine can, it gets no address on the host either.
		options.Options = IsolatedGatewayOptions()
	} else if named {
		options.Options = map[string]string{bridgeNameOption: engineproxy.FunctionBridgeName(name, want.ports)}
	}
	return options
}

// sameFunctionNetwork: an engine cannot change a network's route, labels or bridge, so one that differs is remade.
// The bridge is compared only where one is named: an engine that names its own (Podman) is not remade for it.
func sameFunctionNetwork(found network.Inspect, want network.CreateOptions) bool {
	if found.Internal != want.Internal || found.Labels[engineproxy.FunctionEgressPortsLabel] != want.Labels[engineproxy.FunctionEgressPortsLabel] {
		return false
	}
	bridge, named := want.Options[bridgeNameOption]
	return !named || found.Options[bridgeNameOption] == bridge
}
