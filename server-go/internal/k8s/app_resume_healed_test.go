package k8s

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Three starts fail, then the cluster heals by itself: every copy is up. The release's next start finds it so at once,
// and visitors reach the app.
func TestAnAppThatHealsAfterFailedStartsIsReached(t *testing.T) {
	ctx := context.Background()
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	deployedApp(t, c, app)
	if err := c.PauseAppWorkload(ctx, testNamespace, app.ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := c.ResumeAppWorkload(ctx, testNamespace, app.ID, app.Name, app.Tier, shortWait); !errors.Is(err, ErrAppRollout) {
			t.Fatalf("want a failed rollout, got %v", err)
		}
	}
	dep := readDeployment(t, c, app)
	want := *dep.Spec.Replicas
	dep.Status = appsv1.DeploymentStatus{ObservedGeneration: dep.Generation, Replicas: want, UpdatedReplicas: want, AvailableReplicas: want}
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).UpdateStatus(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d of %d copies up", want, want)
	if err := c.ResumeAppWorkload(ctx, testNamespace, app.ID, app.Name, app.Tier, shortWait); err != nil {
		t.Fatalf("the next start of a healed app: %v", err)
	}
	if err := c.RestoreAppRoute(ctx, testNamespace, app, testRoute); err != nil {
		t.Fatal(err)
	}
	if servicePaused(t, c, app) {
		t.Error("every copy runs and visitors read \"This app is paused\"")
	}
}
