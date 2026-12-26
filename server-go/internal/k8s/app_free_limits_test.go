package k8s

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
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
// The rules live on the app's Service: the controller lets the oldest Ingress of a Service own
// the backend and drops the snippets of the others, but it applies a Service's own snippet
// whichever Ingress that is, so no Ingress can take the cap away by being re-created.
func serviceEdgeRules(workload *AppWorkload) string { return workload.Service.Annotations[snippetKey] }

func TestACappedAppsServiceLimitsItsResponsesAtTheEdgeToTheSameRate(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 8_000_000})
	for _, want := range []string{
		"stick-table type string len 45 size 20k expire 1m store http_req_rate(10s),bytes_out_rate(1s)",
		"filter bwlim-out plan-egress limit 1000000 key str(app)",
		"http-response set-bandwidth-limit plan-egress",
	} {
		if !strings.Contains(serviceEdgeRules(workload), want) {
			t.Errorf("the edge cap lacks %q:\n%s", want, serviceEdgeRules(workload))
		}
	}
}

func TestNoIngressOfACappedAppCarriesTheEdgeLimit(t *testing.T) {
	limits := config.PlanLimits{EgressBitsPerSecond: 8_000_000, DenyWebSocket: true}
	workload := renderLimited(t, wildcardRoute(), limits)
	route := wildcardRoute()
	route.EgressBitsPerSecond, route.DenyWebSocket = limits.EgressBitsPerSecond, limits.DenyWebSocket
	domain := buildAppDomainIngress(testNamespace, minimalApp(), "shop.example.org", AppDomainOptions{Route: route}, false)
	for name, snippet := range map[string]string{"the app's Ingress": workload.Ingress.Annotations[snippetKey], "a custom domain's": domain.Annotations[snippetKey]} {
		if strings.Contains(snippet, "bwlim") || strings.Contains(snippet, "stick-table") || strings.Contains(snippet, "set-bandwidth-limit") {
			t.Errorf("%s carries the edge limit, which a re-created Ingress would take away:\n%s", name, snippet)
		}
		if !strings.Contains(snippet, "deny_status 403") {
			t.Errorf("%s still refuses upgrades: %q", name, snippet)
		}
	}
}

func TestAnUncappedAppsServiceHasNoBandwidthLimit(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{DenyWebSocket: true})
	if rules := serviceEdgeRules(workload); strings.Contains(rules, "bwlim") || strings.Contains(rules, "set-bandwidth-limit") || strings.Contains(rules, "bytes_out_rate") {
		t.Errorf("no cap, no bandwidth limit: %q", rules)
	}
}

// EXC-1319: apps are reached at the edge directly, so one visitor flooding one app took the
// edge every other app shares. Capped or not, on every host of the app, each visitor is limited.
func TestEveryPublicAppLimitsTheRequestsOfOneVisitorAtTheEdge(t *testing.T) {
	for name, limits := range map[string]config.PlanLimits{"capped": {EgressBitsPerSecond: 8_000_000}, "uncapped": {}} {
		rules := serviceEdgeRules(renderLimited(t, wildcardRoute(), limits))
		if strings.Count(rules, "stick-table") != 1 {
			t.Errorf("%s: HAProxy keeps one table per backend, got:\n%s", name, rules)
		}
		table, track, refuse := strings.Index(rules, "http_req_rate(10s)"), strings.Index(rules, "http-request track-sc1 src,ipmask(32,64)"), strings.Index(rules, "status 429")
		if table < 0 || track < table || refuse < track || !strings.Contains(rules, "if { sc1_http_req_rate gt 1000 }") {
			t.Errorf("%s: want table, count, refusal in that order:\n%s", name, rules)
		}
	}
}

func TestAnInternalServiceHasNoEdgeRules(t *testing.T) {
	app := minimalApp()
	app.Internal = true
	if got := edgeLimitAnnotations(app, 8_000_000); got != nil {
		t.Errorf("nothing reaches it through the edge: %v", got)
	}
}

func TestACapUnderEightBitsStillLimitsAtOneBytePerSecond(t *testing.T) {
	workload := renderLimited(t, testRoute, config.PlanLimits{EgressBitsPerSecond: 3})
	if !strings.Contains(serviceEdgeRules(workload), "limit 1 key") {
		t.Errorf("%q", serviceEdgeRules(workload))
	}
}

func TestTheUpgradeRefusalAndTheHTTPSRedirectShareOneIngressSnippetWithoutRepeats(t *testing.T) {
	workload := renderLimited(t, wildcardRoute(), config.PlanLimits{EgressBitsPerSecond: 8_000_000, DenyWebSocket: true})
	snippet := workload.Ingress.Annotations[snippetKey]
	for _, want := range []string{"code 308", "deny_status 403"} {
		if strings.Count(snippet, want) != 1 {
			t.Errorf("%q should appear once:\n%s", want, snippet)
		}
	}
}

func TestAnInternalAppHasNoEdgeLimit(t *testing.T) {
	opts := testRenderOptions
	opts.Limits = config.PlanLimits{EgressBitsPerSecond: 8_000_000}
	workload, err := RenderAppWorkload(testNamespace, internalService(), newResolver(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := workload.Service.Annotations[snippetKey]; ok {
		t.Errorf("an internal service has no edge backend: %q", serviceEdgeRules(workload))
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

func appServiceNow(t *testing.T, c *Client, app *apphost.App) *corev1.Service {
	t.Helper()
	svc, err := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	return svc
}

func deployWith(t *testing.T, c *Client, app *apphost.App, limits config.PlanLimits) {
	t.Helper()
	opts := testRenderOptions
	opts.Limits = limits
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, renderWithOptions(t, app, opts)); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func TestARedeployAppliesAChangedOrRemovedEdgeLimitToTheLiveService(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := minimalApp()
	deployWith(t, c, app, config.PlanLimits{EgressBitsPerSecond: 8_000_000})
	if got := appServiceNow(t, c, app).Annotations[snippetKey]; !strings.Contains(got, "limit 1000000 ") {
		t.Fatalf("first deploy: %q", got)
	}
	// A plan change: the next deploy carries the new rate.
	deployWith(t, c, app, config.PlanLimits{EgressBitsPerSecond: 16_000_000})
	if got := appServiceNow(t, c, app).Annotations[snippetKey]; !strings.Contains(got, "limit 2000000 ") {
		t.Errorf("a changed plan must reach the live Service: %q", got)
	}
	// Uncapped (a paid plan): the limit goes, other annotations stay.
	svc := appServiceNow(t, c, app)
	svc.Annotations["example.org/keep"] = "yes"
	if _, err := c.clientset.CoreV1().Services(testNamespace).Update(context.Background(), svc, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	deployWith(t, c, app, config.PlanLimits{})
	live := appServiceNow(t, c, app)
	if strings.Contains(live.Annotations[snippetKey], "bwlim") {
		t.Errorf("a plan with no cap must lose the limit: %q", live.Annotations[snippetKey])
	}
	if live.Annotations["example.org/keep"] != "yes" {
		t.Errorf("an annotation the platform does not own was removed: %v", live.Annotations)
	}
}

func TestResumingAnAppPutsItsServiceAndEdgeLimitBack(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := minimalApp()
	route := wildcardRoute()
	route.EgressBitsPerSecond = 8_000_000
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, route); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := appServiceNow(t, c, app).Annotations[snippetKey]; !strings.Contains(got, "bwlim-out") {
		t.Errorf("a resumed app must be limited at the edge again: %q", got)
	}
}

func TestAppliedLimitsReadWhatTheLiveWorkloadCarries(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := minimalApp()
	if _, known, err := c.AppliedLimits(context.Background(), testNamespace, app); err != nil || known {
		t.Fatalf("nothing deployed: known %v, %v", known, err)
	}
	opts := testRenderOptions
	opts.Route = wildcardRoute()
	opts.Limits = config.PlanLimits{EgressBitsPerSecond: 750_000, DenyWebSocket: true}
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, renderWithOptions(t, app, opts)); err != nil {
		t.Fatal(err)
	}
	got, known, err := c.AppliedLimits(context.Background(), testNamespace, app)
	if err != nil || !known || got != opts.Limits {
		t.Errorf("limits %+v known %v err %v, want %+v", got, known, err, opts.Limits)
	}
	opts.Limits = config.PlanLimits{}
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, renderWithOptions(t, app, opts)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := c.AppliedLimits(context.Background(), testNamespace, app); got != (config.PlanLimits{}) {
		t.Errorf("an uncapped redeploy leaves no limit behind: %+v", got)
	}
}

func liveDeployment(t *testing.T, c *Client, app *apphost.App) *appsv1.Deployment {
	t.Helper()
	dep, err := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), AppObjectName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("deployment: %v", err)
	}
	return dep
}

// A plan change patches the live route and only the pod template's cap: the deploy stays as it was.
func TestApplyAppLimitsPatchesTheLiveWorkloadInPlace(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := minimalApp()
	route := wildcardRoute()
	opts := testRenderOptions
	opts.Route = route
	opts.Limits = config.PlanLimits{EgressBitsPerSecond: 8_000_000, DenyWebSocket: true}
	opts.DeployID = "dep-1"
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, renderWithOptions(t, app, opts)); err != nil {
		t.Fatal(err)
	}
	before := liveDeployment(t, c, app)
	before.Status = appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
	if _, err := clientset.AppsV1().Deployments(testNamespace).UpdateStatus(context.Background(), before, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := c.ApplyAppLimits(context.Background(), testNamespace, app, config.PlanLimits{}, route); err != nil {
		t.Fatalf("lift the limits: %v", err)
	}
	after := liveDeployment(t, c, app)
	if _, capped := after.Spec.Template.Annotations[egressAnnotation]; capped {
		t.Errorf("an upgrade must lift the pods' cap: %v", after.Spec.Template.Annotations)
	}
	if after.Annotations[appDeployAnnotation] != "dep-1" || after.Spec.Template.Spec.Containers[0].Image != before.Spec.Template.Spec.Containers[0].Image {
		t.Errorf("only the cap may change: deploy %q", after.Annotations[appDeployAnnotation])
	}
	if got := appServiceNow(t, c, app).Annotations[snippetKey]; strings.Contains(got, "bwlim") || !strings.Contains(got, visitorRequestCounter) {
		t.Errorf("the Service must lose the edge cap and keep the visitor limit: %q", got)
	}
	ingress, err := c.clientset.NetworkingV1().Ingresses(testNamespace).Get(context.Background(), AppObjectName(app.Name), metav1.GetOptions{})
	if err != nil || strings.Contains(ingress.Annotations[snippetKey], denyWebSocketSnippet) {
		t.Errorf("the Ingress must stop refusing upgrades: %v %v", err, ingress.Annotations[snippetKey])
	}

	if err := c.ApplyAppLimits(context.Background(), testNamespace, app, config.PlanLimits{EgressBitsPerSecond: 1_000_000, DenyWebSocket: true}, route); err != nil {
		t.Fatalf("cap again: %v", err)
	}
	if got := liveDeployment(t, c, app).Spec.Template.Annotations[egressAnnotation]; got != "1000000" {
		t.Errorf("a downgrade must cap the pods: %q", got)
	}
	if got := appServiceNow(t, c, app).Annotations[snippetKey]; !strings.Contains(got, "bwlim-out") {
		t.Errorf("the Service must carry the edge cap again: %q", got)
	}
}

func TestApplyAppLimitsFailsWhenTheAppHasNoDeployment(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	if err := c.ApplyAppLimits(context.Background(), testNamespace, minimalApp(), config.PlanLimits{}, wildcardRoute()); err == nil {
		t.Error("an app that was never deployed has nothing to patch")
	}
}

// With the pods already at the cap the Deployment is not touched, so nothing rolls.
func TestApplyAppLimitsDoesNotRollPodsAlreadyAtTheCap(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := minimalApp()
	limits := config.PlanLimits{EgressBitsPerSecond: 8_000_000}
	opts := testRenderOptions
	opts.Route, opts.Limits = wildcardRoute(), limits
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, renderWithOptions(t, app, opts)); err != nil {
		t.Fatal(err)
	}
	updates := 0
	clientset.PrependReactor("update", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		updates++
		return false, nil, nil
	})
	if err := c.ApplyAppLimits(context.Background(), testNamespace, app, limits, wildcardRoute()); err != nil {
		t.Fatal(err)
	}
	if updates != 0 {
		t.Errorf("the Deployment was updated %d times though the cap matched", updates)
	}
}

func TestTheLiveDeployOfAnAppIsTheOneItsDeploymentWasAppliedFor(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := minimalApp()
	if id, err := c.LiveAppDeploy(context.Background(), testNamespace, app); err != nil || id != "" {
		t.Fatalf("an app with no deployment has no live deploy: %q %v", id, err)
	}
	opts := testRenderOptions
	opts.DeployID = "dep-live"
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, renderWithOptions(t, app, opts)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if id, err := c.LiveAppDeploy(context.Background(), testNamespace, app); err != nil || id != "dep-live" {
		t.Errorf("live deploy %q %v", id, err)
	}
}
