package k8s

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// deleteAppService drops the app's Service, as a person or a namespace restore might.
func deleteAppService(t *testing.T, c *Client, name string) {
	t.Helper()
	if err := c.clientset.CoreV1().Services(testNamespace).Delete(context.Background(), AppServiceName(name), metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestRecreatedService_RebuildsTheLiveCanaryFromItsDeployment(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	deleteAppService(t, c, app.Name)
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err != nil {
		t.Fatalf("restore: %v", err)
	}
	service := readAppService(t, c, app)
	if service.Annotations[canarySlotAnnotation] != string(SlotGreen) || service.Annotations[canaryPhaseAnnotation] != CanaryLive {
		t.Fatalf("the canary was lost with its Service: %v", service.Annotations)
	}
	if service.Annotations[liveSlotAnnotation] != string(SlotBlue) {
		t.Errorf("live slot %q, want blue", service.Annotations[liveSlotAnnotation])
	}
	if _, slotted := service.Spec.Selector[slotLabel]; slotted {
		t.Errorf("selector %v: a live canary selects both slots", service.Spec.Selector)
	}
	list, err := c.Canaries(context.Background(), testNamespace, time.Now())
	if err != nil || len(list) != 1 || list[0].DeployID != canaryDeployID {
		t.Errorf("Canaries = %+v, %v: the sweep must see it again", list, err)
	}
}

func TestRecreatedService_RefusesTwoDeploymentsThatBothClaimTheCanary(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	if err := c.updateAppDeployment(context.Background(), testNamespace, AppSlotDeploymentName(app.Name, SlotBlue), func(dep *appsv1.Deployment) error {
		dep.Annotations[canaryUntilAnnotation] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	deleteAppService(t, c, app.Name)
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err == nil {
		t.Fatal("rebuilt a Service although both slots claim to be the canary")
	}
}

func TestCloseCanary_TakesTheHoldOffTheDeployment(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	if err := c.CloseCanary(context.Background(), testNamespace, app.Name, app.ID); err != nil {
		t.Fatal(err)
	}
	dep, err := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), AppSlotDeploymentName(app.Name, SlotGreen), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, has := dep.Annotations[canaryUntilAnnotation]; has {
		t.Error("a closed canary's Deployment still claims to be one: a recreated Service would route to it again")
	}
}
