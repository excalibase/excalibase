package k8s

import (
	"context"
	"errors"
	"slices"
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

// runningCanaries answers as the deploy history would with these deploys running as canaries.
func runningCanaries(ids ...string) CanaryStatus {
	return func(_ context.Context, deployID string) (bool, error) { return slices.Contains(ids, deployID), nil }
}

// A promote that died between moving the traffic and clearing the hold left a Deployment that claims to be a canary:
// naming the other slot live would serve from copies a standby's end removes.
func TestRecreatedService_RebuildsNothingForADeployThatIsNoCanary(t *testing.T) {
	for name, status := range map[string]CanaryStatus{"promoted or aborted": runningCanaries(), "nobody to ask": nil} {
		t.Run(name, func(t *testing.T) {
			c, clientset := newLifecycleFakeClient()
			convergeSlots(clientset)
			c.SetCanaryStatus(status)
			app := fullApp()
			openedCanary(t, c, app, time.Now().Add(time.Hour))
			deleteAppService(t, c, app.Name)
			if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err != nil {
				t.Fatal(err)
			}
			annotations := readAppService(t, c, app).Annotations
			if annotations[canarySlotAnnotation] != "" || annotations[liveSlotAnnotation] != "" {
				t.Fatalf("a canary was rebuilt: %v", annotations)
			}
		})
	}
}

func TestRecreatedService_IsNotMadeWhileItsCanaryCannotBeAskedAfter(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	c.SetCanaryStatus(func(context.Context, string) (bool, error) { return false, errors.New("database down") })
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	deleteAppService(t, c, app.Name)
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err == nil {
		t.Fatal("guessed whether a canary runs")
	}
}

func TestRecreatedService_RebuildsTheLiveCanaryFromItsDeployment(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	c.SetCanaryStatus(runningCanaries(canaryDeployID))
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
	c.SetCanaryStatus(runningCanaries(canaryDeployID))
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	if err := c.updateAppDeployment(context.Background(), testNamespace, AppSlotDeploymentName(app.Name, SlotBlue), func(dep *appsv1.Deployment) error {
		dep.Annotations[canaryUntilAnnotation] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		dep.Annotations[appDeployAnnotation] = canaryDeployID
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
	c.SetCanaryStatus(runningCanaries(canaryDeployID))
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
