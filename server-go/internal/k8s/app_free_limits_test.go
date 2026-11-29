package k8s

import (
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"

	"github.com/excalibase/provisioning-poc/internal/config"
)

const (
	egressAnnotation = "kubernetes.io/egress-bandwidth"
	snippetKey       = "haproxy.org/backend-config-snippet"
)

func renderLimited(t *testing.T, route AppRouteOptions, limits config.PlanLimits) *AppWorkload {
	t.Helper()
	opts := testRenderOptions
	opts.Route = route
	opts.Limits = limits
	workload, err := RenderAppWorkload(testNamespace, minimalApp(), newResolver(), opts)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return workload
}

func TestAnAppWithAnEgressCapCarriesTheBandwidthAnnotationOnItsPods(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	if got := workload.Deployment.Spec.Template.Annotations[egressAnnotation]; got != "1000000" {
		t.Errorf("pod annotation %q, want 1000000 bits per second", got)
	}
	if _, onDeployment := workload.Deployment.Annotations[egressAnnotation]; onDeployment {
		t.Error("the CNI reads the pod's annotation, not the Deployment's")
	}
}

func TestAnAppWithNoCapCarriesNoBandwidthAnnotation(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{})
	if _, ok := workload.Deployment.Spec.Template.Annotations[egressAnnotation]; ok {
		t.Errorf("unlimited app must not carry the annotation: %v", workload.Deployment.Spec.Template.Annotations)
	}
}

func TestAnInternalAppIsStillCappedButHasNoRouteToRefuse(t *testing.T) {
	app := internalService()
	opts := testRenderOptions
	opts.Limits = config.PlanLimits{EgressBitsPerSecond: 500_000, DenyWebSocket: true}
	workload, err := RenderAppWorkload(testNamespace, app, newResolver(), opts)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if workload.Deployment.Spec.Template.Annotations[egressAnnotation] != "500000" || workload.Ingress != nil {
		t.Errorf("%v / ingress %v", workload.Deployment.Spec.Template.Annotations, workload.Ingress)
	}
}

func TestDenyWebSocketRefusesTheUpgradeAtTheRoute(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{DenyWebSocket: true})
	snippet := workload.Ingress.Annotations[snippetKey]
	if !strings.Contains(snippet, "http-request deny deny_status 403") || !strings.Contains(snippet, "req.hdr(Upgrade) -m found") || !strings.Contains(snippet, "req.hdr(Connection) -i -m sub upgrade") {
		t.Errorf("the route must refuse WebSocket upgrades with 403: %q", snippet)
	}
}

func TestWebSocketsAreAllowedUnlessAPlanDeniesThem(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	if strings.Contains(workload.Ingress.Annotations[snippetKey], "Upgrade") {
		t.Errorf("a plan that does not deny WebSockets must not refuse them: %q", workload.Ingress.Annotations[snippetKey])
	}
}

func TestTheWebSocketRefusalAndTheHTTPSRedirectShareOneSnippet(t *testing.T) {
	workload := renderLimited(t, wildcardRoute(), config.PlanLimits{DenyWebSocket: true})
	snippet := workload.Ingress.Annotations[snippetKey]
	if !strings.Contains(snippet, "code 308") || !strings.Contains(snippet, "deny_status 403") {
		t.Fatalf("neither may overwrite the other: %q", snippet)
	}
	assertRedirectsWith308(t, workload.Ingress.Annotations)
}

func TestTheRedirectAddedAfterIssuanceKeepsTheWebSocketRefusal(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{DenyWebSocket: true})
	ingress := workload.Ingress.DeepCopy()
	serveAppHostTLS(ingress, ingress.Spec.Rules[0].Host, "tls-secret")
	snippet := ingress.Annotations[snippetKey]
	if !strings.Contains(snippet, "code 308") || !strings.Contains(snippet, "deny_status 403") {
		t.Errorf("issuing the certificate dropped one of them: %q", snippet)
	}
	if strings.Count(snippet, "deny_status 403") != 1 {
		t.Errorf("the refusal must appear once: %q", snippet)
	}
}

func TestACustomDomainIngressRefusesWebSocketsToo(t *testing.T) {
	route := testRoute
	route.DenyWebSocket = true
	ingress := buildAppDomainIngress(testNamespace, minimalApp(), "shop.example.org", AppDomainOptions{Route: route}, true)
	snippet := ingress.Annotations[snippetKey]
	if !strings.Contains(snippet, "deny_status 403") || !strings.Contains(snippet, "code 308") {
		t.Errorf("a custom domain must not be a way round the plan: %q", snippet)
	}
}

func TestAnUpdateOfTheIngressTakesTheSnippetFromTheDesiredOne(t *testing.T) {
	existing := map[string]string{snippetKey: "http-request deny if { src 1.2.3.4 }", "other": "kept"}
	desired := map[string]string{snippetKey: "http-request deny deny_status 403 if { x }"}
	merged := withRedirectAnnotationsOf(existing, desired)
	if merged[snippetKey] != desired[snippetKey] || merged["other"] != "kept" {
		t.Errorf("%v", merged)
	}
}

// Cilium's cap covers what leaves the node; app to edge to client stays on the node, so the
// edge caps the responses too (HAProxy bwlim-out, shared by every connection of the backend).
func TestACappedAppsRouteLimitsItsResponsesAtTheEdgeToTheSameRate(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 8_000_000})
	snippet := workload.Ingress.Annotations[snippetKey]
	for _, want := range []string{
		"stick-table type string len 8 size 1 store bytes_out_rate(1s)",
		"filter bwlim-out plan-egress limit 1000000 key str(app)",
		"http-response set-bandwidth-limit plan-egress",
	} {
		if !strings.Contains(snippet, want) {
			t.Errorf("the edge cap lacks %q:\n%s", want, snippet)
		}
	}
}

func TestAnUncappedAppsRouteHasNoEdgeLimit(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{DenyWebSocket: true})
	if strings.Contains(workload.Ingress.Annotations[snippetKey], "bwlim") {
		t.Errorf("no cap, no limit: %q", workload.Ingress.Annotations[snippetKey])
	}
}

func TestACapUnderEightBitsStillLimitsAtOneBytePerSecond(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 3})
	if !strings.Contains(workload.Ingress.Annotations[snippetKey], "limit 1 key") {
		t.Errorf("%q", workload.Ingress.Annotations[snippetKey])
	}
}

func TestTheEdgeLimitDenyAndRedirectShareOneSnippetWithoutRepeats(t *testing.T) {
	workload := renderLimited(t, wildcardRoute(), config.PlanLimits{EgressBitsPerSecond: 8_000_000, DenyWebSocket: true})
	snippet := workload.Ingress.Annotations[snippetKey]
	for _, want := range []string{"code 308", "deny_status 403", "bwlim-out"} {
		if strings.Count(snippet, want) != 1 {
			t.Errorf("%q should appear once:\n%s", want, snippet)
		}
	}
}

func TestAddBackendSnippetKeepsEachRuleOnce(t *testing.T) {
	ingress := &networkingv1.Ingress{}
	addBackendSnippet(ingress, "rule one")
	addBackendSnippet(ingress, "rule two")
	addBackendSnippet(ingress, "rule one")
	addBackendSnippet(ingress, "rule two")
	if got := ingress.Annotations[snippetKey]; got != "rule one\nrule two" {
		t.Errorf("snippet %q", got)
	}
}

// The controller joins the snippets of every Ingress that reaches a backend, and HAProxy refuses a
// backend that declares its stick-table or a bwlim filter twice, so one Ingress per backend carries them.
func TestTheEdgeLimitIsOnTheAppsOwnIngressAndNotOnItsCustomDomains(t *testing.T) {
	limits := config.PlanLimits{EgressBitsPerSecond: 8_000_000, DenyWebSocket: true}
	primary := renderLimited(t, wildcardRoute(), limits).Ingress
	route := wildcardRoute()
	route.EgressBitsPerSecond, route.DenyWebSocket = limits.EgressBitsPerSecond, limits.DenyWebSocket
	domain := buildAppDomainIngress(testNamespace, minimalApp(), "shop.example.org", AppDomainOptions{Route: route}, false)
	all := primary.Annotations[snippetKey] + "\n" + domain.Annotations[snippetKey]
	for _, once := range []string{"stick-table", "filter bwlim-out", "set-bandwidth-limit"} {
		if got := strings.Count(all, once); got != 1 {
			t.Errorf("%q appears %d times across the app's Ingresses, want 1:\n%s", once, got, all)
		}
	}
	if !strings.Contains(domain.Annotations[snippetKey], "deny_status 403") {
		t.Errorf("a custom domain still refuses upgrades: %q", domain.Annotations[snippetKey])
	}
}
