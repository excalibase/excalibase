package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestAppWorkloadName_IsTheNameTheCopiesCarry(t *testing.T) {
	ctx := context.Background()
	c, clientset := newLifecycleFakeClient()
	deployments := clientset.AppsV1().Deployments(testNamespace)
	app := fullApp()
	want := func(when, asked, name string) {
		t.Helper()
		if got, err := c.AppWorkloadName(ctx, testNamespace, app.ID, asked); err != nil || got != name {
			t.Errorf("%s: %q (%v), want %q", when, got, err, name)
		}
	}
	want("never deployed", app.Name, app.Name)
	deployedApp(t, c, app)
	want("not renamed", app.Name, app.Name)
	want("renamed", "third", app.Name)

	second := fullApp()
	second.Name = "second"
	deployedApp(t, c, second)
	dep := readDeployment(t, c, second)
	dep.CreationTimestamp = metav1.NewTime(time.Now())
	if _, err := deployments.Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	change := func(name string, edit func(*appsv1.Deployment) error) {
		t.Helper()
		if err := c.updateAppDeployment(ctx, testNamespace, AppObjectName(name), edit); err != nil {
			t.Fatal(err)
		}
	}
	down := func(dep *appsv1.Deployment) error { dep.Spec.Replicas = new(int32); return nil }
	want("both run, its present name among them", app.Name, app.Name)
	want("both run under earlier names", "third", "second")
	change(app.Name, pauseDeployment)
	want("one runs, the other is stopped", app.Name, "second")
	change("second", pauseDeployment)
	want("both are stopped, its present name among them", app.Name, app.Name)
	want("both are stopped under earlier names", "third", "second")
	change("second", func(dep *appsv1.Deployment) error {
		delete(dep.Annotations, appPausedReplicasAnnotation)
		return down(dep)
	})
	want("one is down for good, the other can be started", "second", app.Name)
	if got, err := c.AppWorkloadName(ctx, testNamespace, "another-app", app.Name); err != nil || got != app.Name {
		t.Errorf("an app with no copies: %q (%v)", got, err)
	}

	clientset.PrependReactor("list", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("connection refused")
	})
	if _, err := c.AppWorkloadName(ctx, testNamespace, app.ID, app.Name); err == nil {
		t.Error("a cluster that does not answer named the copies")
	}
}
