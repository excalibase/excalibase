//go:build live

package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const livePreDeployImage = testimages.NginxUnprivileged127

func (g *gvisorCluster) renderLive(t *testing.T, namespace string, app *apphost.App, deployID string) *AppWorkload {
	t.Helper()
	workload, err := RenderAppWorkload(namespace, app, nil, AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: liveRoute, DeployID: deployID})
	if err != nil {
		t.Fatalf("render %s: %v", app.Name, err)
	}
	return workload
}

// Run with: go test ./internal/k8s/ -tags=live -run TestK3sPreDeploy/systrap -v -timeout 30m
// EXC-907: on a real cluster under the sandbox runtime, a pre-deploy command
// reports its exit code and output and leaves nothing; a deploy that never
// gets healthy is put back to the previous one.
func TestK3sPreDeploy(t *testing.T) {
	t.Run(gvisorPlatformSystrap, func(t *testing.T) {
		g := startGVisorK3s(t, gvisorPlatformSystrap)
		namespace := g.createNamespace(t, "org1-proj1")
		t.Run("a failing command", func(t *testing.T) { checkPreDeployFailure(t, g, namespace) })
		t.Run("a passing command", func(t *testing.T) { checkPreDeployPass(t, g, namespace) })
		t.Run("a deploy that never gets healthy rolls back", func(t *testing.T) { checkUnhealthyDeployRollsBack(t, g, namespace) })
	})
}

func preDeployLive(name string, command ...string) *apphost.App {
	app := liveApp(name, livePreDeployImage, 8080)
	app.PreDeployCommand = command
	return app
}

func assertNoPreDeployLeft(t *testing.T, g *gvisorCluster, namespace string) {
	t.Helper()
	jobs, err := g.clientset.BatchV1().Jobs(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(jobs.Items) != 0 {
		t.Errorf("jobs left: %d (%v)", len(jobs.Items), err)
	}
	secrets, err := g.clientset.CoreV1().Secrets(namespace).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets.Items {
		if strings.HasPrefix(secret.Name, preDeployJobPrefix) {
			t.Errorf("secret left: %s", secret.Name)
		}
	}
}

func checkPreDeployFailure(t *testing.T, g *gvisorCluster, namespace string) {
	app := preDeployLive("pdfail", "sh", "-c", "echo migrating; echo trouble 1>&2; exit 3")
	oneOff, err := RenderPreDeploy(namespace, app, nil, AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: liveRoute, DeployID: "dep-pd-fail"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := g.client.RunPreDeploy(context.Background(), namespace, oneOff, 4*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExitCode != 3 || result.TimedOut || result.Failure != "" || !strings.Contains(result.Output, "migrating") {
		t.Fatalf("result %+v", result)
	}
	assertNoPreDeployLeft(t, g, namespace)
}

func checkPreDeployPass(t *testing.T, g *gvisorCluster, namespace string) {
	app := preDeployLive("pdpass", "sh", "-c", "echo done")
	oneOff, err := RenderPreDeploy(namespace, app, nil, AppRenderOptions{TmpPercent: 25, RuntimeClass: gvisorRuntimeClass, Route: liveRoute, DeployID: "dep-pd-pass"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := g.client.RunPreDeploy(context.Background(), namespace, oneOff, 4*time.Minute)
	if err != nil || result.ExitCode != 0 || result.Failure != "" || !strings.Contains(result.Output, "done") {
		t.Fatalf("result %+v (%v)", result, err)
	}
	assertNoPreDeployLeft(t, g, namespace)
}

func checkUnhealthyDeployRollsBack(t *testing.T, g *gvisorCluster, namespace string) {
	ctx := context.Background()
	good := liveApp("rollback", livePreDeployImage, 8080)
	goodWorkload := g.renderLive(t, namespace, good, "dep-good")
	if err := g.client.ApplyAppWorkload(ctx, namespace, goodWorkload); err != nil {
		t.Fatal(err)
	}
	name := AppObjectName("rollback")
	if err := g.client.WaitForAppRollout(ctx, namespace, name, "dep-good", 4*time.Minute); err != nil {
		t.Fatalf("the good deploy: %v", err)
	}
	servingBefore := g.appPod(t, namespace, "rollback").Name

	broken := liveApp("rollback", livePreDeployImage, 8080)
	broken.Args = []string{"sh", "-c", "echo cannot start; exit 1"}
	if err := g.client.ApplyAppWorkload(ctx, namespace, g.renderLive(t, namespace, broken, "dep-bad")); err != nil {
		t.Fatal(err)
	}
	if err := g.client.WaitForAppRollout(ctx, namespace, name, "dep-bad", 5*time.Minute); err == nil {
		t.Fatal("a container that exits at once must not roll out")
	}
	tail, err := g.client.DeployLogTail(ctx, namespace, "app-rollback", name, "dep-bad", 20)
	if err != nil || !strings.Contains(tail, "cannot start") {
		t.Errorf("log tail %q (%v)", tail, err)
	}
	available, _ := g.client.AppAvailableReplicas(ctx, namespace, name)
	if available != 1 {
		t.Errorf("the previous deploy must keep serving while the new one fails, available %d", available)
	}

	if err := g.client.RollBackAppWorkload(ctx, namespace, "dep-bad", goodWorkload); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if err := g.client.WaitForAppRollout(ctx, namespace, name, "dep-good", 4*time.Minute); err != nil {
		t.Fatalf("the previous deploy must be ready again: %v", err)
	}
	dep, err := g.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil || dep.Annotations[appDeployAnnotation] != "dep-good" || len(dep.Spec.Template.Spec.Containers[0].Args) != 0 {
		t.Fatalf("the deployment must describe the good deploy again: %v %v", dep.Annotations, err)
	}
	if after := g.appPod(t, namespace, "rollback").Name; after != servingBefore {
		t.Errorf("the serving pod was replaced: %s then %s", servingBefore, after)
	}
}
