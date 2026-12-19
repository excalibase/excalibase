package k8s

import (
	"context"
	"errors"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestWithdrawProjectWorkloads_ReportsWhatTheAPIRefused(t *testing.T) {
	for _, step := range []struct{ verb, resource string }{
		{"list", "services"}, {"update", "services"}, {"list", "deployments"}, {"update", "deployments"},
	} {
		t.Run(step.verb+" "+step.resource, func(t *testing.T) {
			c, clientset := newLifecycleFakeClient()
			app := fullApp()
			deployedApp(t, c, app)
			clientset.PrependReactor(step.verb, step.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("api server down")
			})
			if err := c.WithdrawProjectWorkloads(context.Background(), testNamespace, withRoutes); err == nil {
				t.Fatal("want the API's refusal")
			}
		})
	}
}

// withRoutes is an install with app hosting on: provisioning manages app routes.
var withRoutes = WithdrawOptions{AppRoutes: true}

// Without app hosting the platform grants no access to Ingresses (EXC-567):
// a deletion must still stop the function runtime and never read a route.
func TestWithdrawProjectWorkloads_WithoutAppHostingNeverTouchesRoutes(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, testNamespace, DenoRuntimeSpec{Image: "deno:1.0.0", RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	foreign := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "db-public", Namespace: testNamespace}}
	if _, err := clientset.NetworkingV1().Ingresses(testNamespace).Create(ctx, foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	forbidden := apierrors.NewForbidden(networkingv1.Resource("ingresses"), "", errors.New("no ingress access"))
	clientset.PrependReactor("*", "ingresses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, forbidden
	})

	if err := c.WithdrawProjectWorkloads(ctx, testNamespace, WithdrawOptions{}); err != nil {
		t.Fatalf("withdraw without app hosting: %v", err)
	}
	deno, err := c.clientset.AppsV1().Deployments(testNamespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("deno deployment: %v", err)
	}
	if *deno.Spec.Replicas != 0 {
		t.Fatalf("deno replicas %d, want the function runtime stopped", *deno.Spec.Replicas)
	}
}

func TestRestartFunctionRuntime_RefusesAnUnreadableCount(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, testNamespace, DenoRuntimeSpec{Image: "deno:1.0.0", RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	dep, _ := c.clientset.AppsV1().Deployments(testNamespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	dep.Annotations = map[string]string{appPausedReplicasAnnotation: "x"}
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.RestartFunctionRuntime(ctx, testNamespace); err == nil {
		t.Fatal("an unreadable count must not be guessed")
	}
	if err := c.EnsureDenoRuntime(ctx, testNamespace, DenoRuntimeSpec{Image: "deno:1.0.0", RuntimeSecret: "s"}); err == nil {
		t.Fatal("a function deploy must not guess it either")
	}
}

func TestRestoreAppRoute_RefusesARouteWithoutAnIngressClass(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	if err := c.RestoreAppRoute(context.Background(), testNamespace, fullApp(), AppRouteOptions{}); err == nil {
		t.Fatal("want the render refusal")
	}
}

func TestMockClient_ProjectWorkloads(t *testing.T) {
	m := NewMockClient()
	ctx := context.Background()
	app := &apphost.App{ID: "a1", Name: "web"}
	if err := m.WithdrawProjectWorkloads(ctx, "ns1", withRoutes); err != nil || len(m.WithdrawnWorkloads) != 1 {
		t.Fatalf("withdraw: %v %v", err, m.WithdrawnWorkloads)
	}
	if len(m.WithdrawOptions) != 1 || m.WithdrawOptions[0] != withRoutes {
		t.Fatalf("withdraw options = %v, want the ones asked for", m.WithdrawOptions)
	}
	if err := m.RestartFunctionRuntime(ctx, "ns1"); err != nil || len(m.RestartedRuntimes) != 1 {
		t.Fatalf("restart: %v %v", err, m.RestartedRuntimes)
	}
	if err := m.RestoreAppRoute(ctx, "ns1", app, AppRouteOptions{}); err != nil || m.RestoredRoutes["ns1/a1"] != app {
		t.Fatalf("restore: %v %v", err, m.RestoredRoutes)
	}
	boom := errors.New("boom")
	m.WithdrawErr, m.RestartRuntimeErr, m.RestoreRouteErr = boom, boom, boom
	if m.WithdrawProjectWorkloads(ctx, "ns1", withRoutes) == nil || m.RestartFunctionRuntime(ctx, "ns1") == nil ||
		m.RestoreAppRoute(ctx, "ns1", app, AppRouteOptions{}) == nil {
		t.Fatal("want the scripted errors")
	}
}

func listIngressNames(t *testing.T, c *Client) []string {
	t.Helper()
	list, err := c.clientset.NetworkingV1().Ingresses(testNamespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list ingresses: %v", err)
	}
	return namesOf(list.Items)
}

func TestWithdrawProjectWorkloads_KeepsEveryAppRouteAnswersPausedAndScalesEverythingToZero(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	ctx := context.Background()
	app := fullApp()
	deployedApp(t, c, app)
	if err := c.SyncAppDomains(ctx, testNamespace, app, []string{"shop.example.com"}, testDomainOptions); err != nil {
		t.Fatalf("sync domains: %v", err)
	}
	foreign := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: "db-public", Namespace: testNamespace}}
	if _, err := c.clientset.NetworkingV1().Ingresses(testNamespace).Create(ctx, foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.EnsureDenoRuntime(ctx, testNamespace, DenoRuntimeSpec{Image: "deno:1.0.0", RuntimeSecret: "s"}); err != nil {
		t.Fatalf("deno runtime: %v", err)
	}

	if err := c.WithdrawProjectWorkloads(ctx, testNamespace, withRoutes); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	// The routes stay: an Ingress that goes leaves its host without a certificate, and the edge then
	// shows a stranger whatever certificate it loaded first (a customer's). The page answers instead.
	names := listIngressNames(t, c)
	if len(names) != 3 {
		t.Fatalf("ingresses = %v, want the app host, its custom domain and the one no app owns", names)
	}
	if !servicePaused(t, c, app) {
		t.Fatal("the app's Service must answer the paused page")
	}
	if dep := readDeployment(t, c, app); *dep.Spec.Replicas != 0 || dep.Annotations[appPausedReplicasAnnotation] == "" {
		t.Fatalf("app deployment replicas %d annotations %v, want 0 and the count remembered", *dep.Spec.Replicas, dep.Annotations)
	}
	deno, err := c.clientset.AppsV1().Deployments(testNamespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("deno deployment: %v", err)
	}
	if *deno.Spec.Replicas != 0 || deno.Annotations[appPausedReplicasAnnotation] != "1" {
		t.Fatalf("deno replicas %d annotations %v, want stopped with 1 remembered", *deno.Spec.Replicas, deno.Annotations)
	}
	// Idempotent: a repeated withdrawal keeps the remembered counts.
	if err := c.WithdrawProjectWorkloads(ctx, testNamespace, withRoutes); err != nil {
		t.Fatalf("withdraw again: %v", err)
	}
	if dep := readDeployment(t, c, app); dep.Annotations[appPausedReplicasAnnotation] == "0" {
		t.Fatal("a second withdrawal must not overwrite the remembered replica count")
	}
}

func TestWithdrawProjectWorkloads_InAnEmptyNamespaceDoesNothing(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	if err := c.WithdrawProjectWorkloads(context.Background(), testNamespace, withRoutes); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
}

func TestRestartFunctionRuntime_RestoresTheStoppedRuntime(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	ctx := context.Background()
	if err := c.EnsureDenoRuntime(ctx, testNamespace, DenoRuntimeSpec{Image: "deno:1.0.0", RuntimeSecret: "s"}); err != nil {
		t.Fatal(err)
	}
	if err := c.WithdrawProjectWorkloads(ctx, testNamespace, withRoutes); err != nil {
		t.Fatal(err)
	}

	if err := c.RestartFunctionRuntime(ctx, testNamespace); err != nil {
		t.Fatalf("restart: %v", err)
	}
	deno, _ := c.clientset.AppsV1().Deployments(testNamespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if *deno.Spec.Replicas != 1 {
		t.Fatalf("replicas = %d, want 1", *deno.Spec.Replicas)
	}
	if _, kept := deno.Annotations[appPausedReplicasAnnotation]; kept {
		t.Fatal("the remembered count is cleared once restored")
	}
	if err := c.RestartFunctionRuntime(ctx, testNamespace); err != nil {
		t.Fatalf("restart of a running runtime: %v", err)
	}
}

func TestRestartFunctionRuntime_WithoutARuntimeDoesNothing(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	if err := c.RestartFunctionRuntime(context.Background(), testNamespace); err != nil {
		t.Fatalf("restart: %v", err)
	}
}

func TestEnsureDenoRuntime_StartsARuntimeAProjectDeletionStopped(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	ctx := context.Background()
	spec := DenoRuntimeSpec{Image: "deno:1.0.0", RuntimeSecret: "s"}
	if err := c.EnsureDenoRuntime(ctx, testNamespace, spec); err != nil {
		t.Fatal(err)
	}
	if err := c.WithdrawProjectWorkloads(ctx, testNamespace, withRoutes); err != nil {
		t.Fatal(err)
	}

	if err := c.EnsureDenoRuntime(ctx, testNamespace, spec); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	deno, _ := c.clientset.AppsV1().Deployments(testNamespace).Get(ctx, denoRuntimeName, metav1.GetOptions{})
	if *deno.Spec.Replicas != 1 {
		t.Fatalf("replicas = %d, want the runtime running again", *deno.Spec.Replicas)
	}
}

func TestRestoreAppRoute_PutsBackTheIngressAWithdrawalRemoved(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	ctx := context.Background()
	app := fullApp()
	deployedApp(t, c, app)
	if err := c.WithdrawProjectWorkloads(ctx, testNamespace, withRoutes); err != nil {
		t.Fatal(err)
	}

	if err := c.RestoreAppRoute(ctx, testNamespace, app, testRoute); err != nil {
		t.Fatalf("restore: %v", err)
	}
	ingress, err := c.clientset.NetworkingV1().Ingresses(testNamespace).Get(ctx, AppObjectName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("ingress: %v", err)
	}
	host, _ := testRoute.Public().Hostname(app.Name, app.ProjectID)
	if ingress.Spec.Rules[0].Host != host {
		t.Fatalf("host = %s, want %s", ingress.Spec.Rules[0].Host, host)
	}
}

func TestRestoreAppRoute_GivesAnInternalServiceNoRoute(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	ctx := context.Background()
	app := fullApp()
	app.Internal = true
	app.InternalPorts = []apphost.InternalPort{{Port: 5432, Protocol: "TCP"}}

	if err := c.RestoreAppRoute(ctx, testNamespace, app, testRoute); err != nil {
		t.Fatalf("restore: %v", err)
	}
	_, err := c.clientset.NetworkingV1().Ingresses(testNamespace).Get(ctx, AppObjectName(app.Name), metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("got %v, an internal service has no ingress", err)
	}
}

func servicePaused(t *testing.T, c *Client, app *apphost.App) bool {
	t.Helper()
	svc, err := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read service: %v", err)
	}
	return strings.Contains(svc.Annotations[haproxyBackendSnippet], pausedPageRule) && svc.Annotations[appPausedRouteAnnotation] == "true"
}

func TestPauseAppWorkload_AnswersThePausedPageAndAResumeEndsIt(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	deployedApp(t, c, app)
	if servicePaused(t, c, app) {
		t.Fatal("a running app is not paused")
	}
	if err := c.PauseAppWorkload(context.Background(), testNamespace, app.ID); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if !servicePaused(t, c, app) {
		t.Fatal("a paused app's Service must answer the paused page")
	}
	if err := c.PauseAppWorkload(context.Background(), testNamespace, app.ID); err != nil {
		t.Fatalf("pause again: %v", err)
	}
	svc, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if strings.Count(svc.Annotations[haproxyBackendSnippet], pausedPageRule) != 1 {
		t.Fatalf("a second pause must not repeat the rule: %q", svc.Annotations[haproxyBackendSnippet])
	}
	// The restore of the route is what resume and a cancelled deletion run.
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if servicePaused(t, c, app) {
		t.Fatal("a restored route must serve the app again")
	}
	if svc, _ = c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{}); strings.Contains(svc.Annotations[haproxyBackendSnippet], "http-request return") {
		t.Fatalf("the paused rule is left behind: %q", svc.Annotations[haproxyBackendSnippet])
	}
}

func TestPausedPage_KeepsTheEdgeLimitBesideIt(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	opts := testRoute
	opts.EgressBitsPerSecond = 8_000_000
	route, err := buildAppRoute(testNamespace, app, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.applyAppService(context.Background(), testNamespace, route.service); err != nil {
		t.Fatal(err)
	}
	if err := c.pageAppServices(context.Background(), testNamespace, appOwnedSelector(app.ID), true); err != nil {
		t.Fatal(err)
	}
	svc, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	snippet := svc.Annotations[haproxyBackendSnippet]
	if !strings.Contains(snippet, "bwlim-out") || !strings.Contains(snippet, pausedPageRule) {
		t.Fatalf("both the edge limit and the paused page must stay in the snippet: %q", snippet)
	}
}
