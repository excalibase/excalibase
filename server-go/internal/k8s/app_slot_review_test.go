package k8s

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

var standbyEnds = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

// switchedToGreen is an adopted app with green live and blue on standby until standbyEnds.
func switchedToGreen(t *testing.T) (*Client, *apphost.App, *AppWorkload) {
	t.Helper()
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds); err != nil {
		t.Fatal(err)
	}
	return c, app, green
}

func TestApplyAppSlot_ANewVersionInTheStandbySlotDropsTheOldStandbyTime(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue, _ := mustRender(t, app, newResolver()).IntoSlot(SlotBlue)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, blue); err != nil {
		t.Fatal(err)
	}
	if _, kept := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; kept {
		t.Error("the slot runs a new version: the old standby time would stop it when it passes")
	}
	if n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, standbyEnds.Add(time.Hour)); err != nil || n != 0 {
		t.Errorf("retired %d, %v; the new version in the idle slot must keep its copies", n, err)
	}
}

func TestFlipAppSlot_SwitchingBackClearsTheStandbyTimeOfTheSlotThatServesAgain(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue, _ := mustRender(t, app, newResolver()).IntoSlot(SlotBlue)
	if err := c.FlipAppSlot(context.Background(), testNamespace, blue, SlotBlue, standbyEnds.Add(time.Hour)); err != nil {
		t.Fatalf("switch back: %v", err)
	}
	if _, kept := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; kept {
		t.Error("the slot that serves again still carries its old standby time")
	}
	if _, err := c.RetireExpiredStandbys(context.Background(), testNamespace, standbyEnds.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := *readSlotDeployment(t, c, app, SlotBlue).Spec.Replicas; got != 3 {
		t.Errorf("the slot that serves runs %d replicas", got)
	}
}

func TestStopExpiredStandby_OnlyStopsACopyWhoseStandbyTimeIsStillThereAndPassed(t *testing.T) {
	three := int32(3)
	c, _ := newLifecycleFakeClient()
	cases := map[string]struct {
		annotations map[string]string
		stopped     bool
	}{
		"no standby time":  {nil, false},
		"time not reached": {map[string]string{standbyUntilAnnotation: standbyEnds.Add(time.Hour).Format(time.RFC3339)}, false},
		"time passed":      {map[string]string{standbyUntilAnnotation: standbyEnds.Add(-time.Hour).Format(time.RFC3339)}, true},
	}
	for name, tc := range cases {
		dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "elsewhere", Annotations: tc.annotations}, Spec: appsv1.DeploymentSpec{Replicas: &three}}
		if err := c.stopExpiredStandby(context.Background(), testNamespace, standbyEnds)(dep); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if stopped := *dep.Spec.Replicas == 0; stopped != tc.stopped {
			t.Errorf("%s: stopped = %v", name, stopped)
		}
	}
}

func TestFlipAppSlot_RefusesATargetThatIsNotTheSlotItsWorkloadRunsIn(t *testing.T) {
	c, app, green := switchedToGreen(t)
	blueWorkload, _ := mustRender(t, app, newResolver()).IntoSlot(SlotBlue)
	for name, call := range map[string]func() error{
		"a name that is no slot": func() error {
			return c.FlipAppSlot(context.Background(), testNamespace, blueWorkload, AppSlot("purple"), standbyEnds)
		},
		"a workload of the other slot": func() error {
			return c.FlipAppSlot(context.Background(), testNamespace, green, SlotBlue, standbyEnds)
		},
		"nothing rendered": func() error {
			return c.FlipAppSlot(context.Background(), testNamespace, nil, SlotBlue, standbyEnds)
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	service, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if service.Annotations[liveSlotAnnotation] != string(SlotGreen) {
		t.Errorf("a refused flip moved the Service: %v", service.Annotations)
	}
}

func TestFlipAppSlot_RefusesATargetWithNoReadyCopies(t *testing.T) {
	c, clientset := newLifecycleFakeClient() // no controller: nothing ever becomes ready
	app := fullApp()
	deployedApp(t, c, app)
	if err := c.recordLiveSlot(context.Background(), testNamespace, app, SlotBlue); err != nil {
		t.Fatal(err)
	}
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	_ = clientset
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds); err == nil {
		t.Error("traffic was sent to a slot with no ready copies")
	}
}

func TestFlipAppSlot_AnInternalVersionRemovesThePublicRouteOfThePrimaryName(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	if _, err := c.clientset.NetworkingV1().Ingresses(testNamespace).Get(context.Background(), AppObjectName(app.Name), metav1.GetOptions{}); err != nil {
		t.Fatalf("setup: the public app has no Ingress: %v", err)
	}
	internal := *app
	internal.Internal = true
	internal.Port = 0
	internal.HealthCheckPath = ""
	internal.InternalPorts = []apphost.InternalPort{{Port: 6379, Protocol: apphost.ProtocolTCP}}
	green, err := mustRender(t, &internal, newResolver()).IntoSlot(SlotGreen)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds); err != nil {
		t.Fatal(err)
	}
	_, err = c.clientset.NetworkingV1().Ingresses(testNamespace).Get(context.Background(), AppObjectName(app.Name), metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("the internal version still has the public route: %v", err)
	}
}

func TestAdoptBlueSlot_ARetryAfterATimeoutStillWaitsForTheRollout(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	app := fullApp()
	deployedApp(t, c, app)
	dep := readDeployment(t, c, app)
	delete(dep.Spec.Template.Labels, slotLabel)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, 50*time.Millisecond); err == nil {
		t.Fatal("setup: nothing converges, the first call must time out")
	}
	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, 50*time.Millisecond); err == nil {
		t.Error("the retry recorded blue as live while the relabel never converged")
	}
	service, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if service.Annotations[liveSlotAnnotation] != "" && service.Spec.Selector[slotLabel] == string(SlotBlue) {
		t.Errorf("the Service selects blue before its pods exist: %v", service.Spec.Selector)
	}
	_ = clientset
}

// convergeSlots makes every Deployment ready as soon as it is created or updated: there is no controller.
func convergeSlots(clientset *fake.Clientset) {
	convergeOnUpdate(clientset)
	clientset.PrependReactor("create", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		dep := action.(k8stesting.CreateAction).GetObject().(*appsv1.Deployment)
		want := *dep.Spec.Replicas
		dep.Status = appsv1.DeploymentStatus{Replicas: want, UpdatedReplicas: want, AvailableReplicas: want}
		return false, nil, nil
	})
}

func TestApplyAppSlot_AClashWithAnotherAppsDeploymentWritesNoSecret(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	other := green.Deployment.DeepCopy()
	other.Labels = map[string]string{AppLabelApp: "someone-else"}
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Create(context.Background(), other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err == nil {
		t.Fatal("a Deployment of another app holds the name")
	}
	if _, err := c.clientset.CoreV1().Secrets(testNamespace).Get(context.Background(), green.EnvSecret.Name, metav1.GetOptions{}); err == nil {
		t.Error("a Secret was written before the owner was known")
	}
}
