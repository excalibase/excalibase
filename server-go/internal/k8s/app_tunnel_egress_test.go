package k8s

import (
	"maps"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
)

// tunnelApp is the Cloudflare Tunnel connector as the template creates it (EXC-926).
func tunnelApp() *apphost.App {
	app := minimalApp()
	app.Name = "cloudflared"
	app.Port = 0
	app.Internal = true
	app.InternalPorts = []apphost.InternalPort{{Port: 2000, Protocol: apphost.ProtocolTCP}}
	app.Egress = apphost.EgressCloudflareTunnel
	return app
}

func renderTunnel(t *testing.T, opts AppRenderOptions) *AppWorkload {
	t.Helper()
	workload, err := RenderAppWorkload(testNamespace, tunnelApp(), newResolver(), opts)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return workload
}

// Spelled out rather than read from the renderer: Cloudflare's tunnel edge, region1 and region2.
var wantTunnelCIDRs = []string{"198.41.192.0/24", "198.41.200.0/24", "2606:4700:a0::/48", "2606:4700:a8::/48"}

func TestTunnelEgressReachesOnlyDNSTheDatabasesAndCloudflare(t *testing.T) {
	options := testRenderOptions
	options.Edge = testEdge
	spec := egressSpec(t, renderTunnel(t, options))
	if len(spec.Egress) != 4 {
		t.Fatalf("want DNS, the project's two database kinds and Cloudflare, got %d rules: %+v", len(spec.Egress), spec.Egress)
	}
	assertDNSRule(t, spec.Egress[0])
	assertCNPGRuleWithDocumentDB(t, spec.Egress[1])
	assertMySQLRuleIsLocal(t, spec.Egress[2])
	assertCloudflareTunnelRule(t, spec.Egress[3])
	for _, rule := range spec.Egress {
		if slices.Contains(rule.ToEntities, worldEntity) {
			t.Errorf("the connector must not reach the internet at large: %+v", rule)
		}
	}
}

// Postgres and DocumentDB (the Mongo gateway on 10260) are both CNPG instances in this namespace.
func assertCNPGRuleWithDocumentDB(t *testing.T, rule ciliumEgressRule) {
	t.Helper()
	if len(rule.ToEndpoints) != 1 || !maps.Equal(rule.ToEndpoints[0].MatchLabels, map[string]string{"cnpg.io/podRole": "instance"}) {
		t.Errorf("the database rule must select this namespace's database pods only, got %+v", rule.ToEndpoints)
	}
	assertPorts(t, "database", rule.ToPorts, ciliumPort{Port: "5432", Protocol: "TCP"}, ciliumPort{Port: "10260", Protocol: "TCP"})
	assertNoAddressPeers(t, rule)
}

func assertCloudflareTunnelRule(t *testing.T, rule ciliumEgressRule) {
	t.Helper()
	var got []string
	for _, cidr := range rule.ToCIDRSet {
		got = append(got, cidr.CIDR)
	}
	if !slices.Equal(got, wantTunnelCIDRs) || len(rule.ToEntities) != 0 || len(rule.ToEndpoints) != 0 {
		t.Errorf("the tunnel rule must be Cloudflare's tunnel ranges only, got %+v", rule)
	}
	assertPorts(t, "tunnel", rule.ToPorts, ciliumPort{Port: "7844", Protocol: "TCP"}, ciliumPort{Port: "7844", Protocol: "UDP"})
}

// Deny wins over the project's private network, so the tunnel never fronts a sibling app,
// and no sibling reaches the connector either.
func TestTunnelEgressDeniesSiblingAppsBothWays(t *testing.T) {
	spec := egressSpec(t, renderTunnel(t, testRenderOptions))
	if len(spec.EgressDeny) != 2 {
		t.Fatalf("want a range deny and a sibling-app deny, got %+v", spec.EgressDeny)
	}
	var ranges []string
	for _, cidr := range spec.EgressDeny[0].ToCIDRSet {
		ranges = append(ranges, cidr.CIDR)
	}
	if !slices.Equal(ranges, wantDeniedRanges) {
		t.Errorf("denied ranges = %v", ranges)
	}
	siblings := map[string]string{"excalibase.io/component": appComponentLabel}
	if deny := spec.EgressDeny[1]; len(deny.ToEndpoints) != 1 || !maps.Equal(deny.ToEndpoints[0].MatchLabels, siblings) {
		t.Errorf("egress to sibling apps must be denied, got %+v", deny)
	}
	if len(spec.IngressDeny) != 1 || len(spec.IngressDeny[0].FromEndpoints) != 1 ||
		!maps.Equal(spec.IngressDeny[0].FromEndpoints[0].MatchLabels, siblings) {
		t.Errorf("ingress from sibling apps must be denied, got %+v", spec.IngressDeny)
	}
}

// The default profile keeps its rules and opens no deny on ingress.
func TestDefaultEgressHasNoIngressDeny(t *testing.T) {
	if spec := egressSpec(t, mustRender(t, fullApp(), newResolver())); len(spec.IngressDeny) != 0 {
		t.Fatalf("a default app has no ingress deny: %+v", spec.IngressDeny)
	}
}

// A Free project's connector is held to the plan's bandwidth cap like any app (EXC-899).
func TestTunnelConnectorCarriesThePlanBandwidthCap(t *testing.T) {
	options := testRenderOptions
	options.Limits = config.PlanLimits{EgressBitsPerSecond: 1_000_000}
	if got := renderTunnel(t, options).Deployment.Spec.Template.Annotations[egressAnnotation]; got != "1000000" {
		t.Fatalf("bandwidth annotation %q", got)
	}
}
