package k8s

import (
	"strings"
	"testing"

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
	if !strings.Contains(snippet, "http-request deny deny_status 403") || !strings.Contains(snippet, "Upgrade") || !strings.Contains(snippet, "websocket") {
		t.Errorf("the route must refuse WebSocket upgrades with 403: %q", snippet)
	}
}

func TestWebSocketsAreAllowedUnlessAPlanDeniesThem(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 1_000_000})
	if strings.Contains(workload.Ingress.Annotations[snippetKey], "websocket") {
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
