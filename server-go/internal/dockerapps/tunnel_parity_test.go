package dockerapps

import (
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// EXC-926: on a single host the Cloudflare Tunnel connector is an app with no
// route, no published port and no edge; its only port is cloudflared's metrics, the probe.
func TestTunnelConnectorRunsWithNoPublishedPortOrRoute(t *testing.T) {
	h := newHarness(t, nil)
	app := freeApp()
	app.Name, app.Internal, app.Port, app.HealthCheckPath = "cloudflared", true, 0, ""
	app.InternalPorts = []apphost.InternalPort{{Port: 2000, Protocol: apphost.ProtocolTCP}}
	app.Egress = apphost.EgressCloudflareTunnel
	h.rollout(app, "dep-1")
	if route := h.route(); route != "" {
		t.Fatalf("the connector was routed:\n%s", route)
	}
	if slices.Contains(h.engine.networks[testNet].members, "edge01") {
		t.Fatal("the edge joined for a connector")
	}
	containers := h.engine.appContainers("app-01")
	if len(containers) != 1 || len(containers[0].host.PortBindings) != 0 || containers[0].host.PublishAllPorts {
		t.Fatalf("the connector publishes a port: %+v", containers)
	}
}
