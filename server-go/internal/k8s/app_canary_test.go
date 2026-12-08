package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const canaryDeployID = "deploy-canary"

// startedCanary adopts blue, applies the new version into green at copies, and marks green as a starting canary.
func startedCanary(t *testing.T, c *Client, app *apphost.App, copies int32) *AppWorkload {
	t.Helper()
	adoptedBlue(t, c, app)
	next := *app
	next.Image = "registry.example.com/web:v2"
	options := testRenderOptions
	options.DeployID = canaryDeployID
	workload, err := RenderAppWorkload(testNamespace, &next, newResolver(), options)
	if err != nil {
		t.Fatal(err)
	}
	green, err := workload.IntoSlot(SlotGreen)
	if err != nil {
		t.Fatal(err)
	}
	green.Deployment.Spec.Replicas = &copies
	ctx := context.Background()
	if err := c.BeginCanary(ctx, testNamespace, app.Name, app.ID, SlotGreen); err != nil {
		t.Fatalf("BeginCanary: %v", err)
	}
	if err := c.ApplyAppSlot(ctx, testNamespace, green); err != nil {
		t.Fatalf("ApplyAppSlot: %v", err)
	}
	return green
}

func openedCanary(t *testing.T, c *Client, app *apphost.App, until time.Time) *AppWorkload {
	t.Helper()
	green := startedCanary(t, c, app, 1)
	// The slot a canary takes may still carry the stop time of the standby it overwrote.
	if err := c.updateAppDeployment(context.Background(), testNamespace, green.Deployment.Name, func(dep *appsv1.Deployment) error {
		dep.Annotations[standbyUntilAnnotation] = time.Now().Add(time.Minute).Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.OpenCanary(context.Background(), testNamespace, app.Name, app.ID, canaryDeployID, SlotGreen, until); err != nil {
		t.Fatalf("OpenCanary: %v", err)
	}
	return green
}

func readAppService(t *testing.T, c *Client, app *apphost.App) *corev1.Service {
	t.Helper()
	service, err := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the service: %v", err)
	}
	return service
}

func TestBeginCanary_MarksItStartingAndSendsItNothing(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	startedCanary(t, c, app, 1)

	service := readAppService(t, c, app)
	if service.Annotations[canarySlotAnnotation] != string(SlotGreen) || service.Annotations[canaryPhaseAnnotation] != CanaryStarting {
		t.Errorf("annotations = %v, want green starting", service.Annotations)
	}
	if service.Spec.Selector[slotLabel] != string(SlotBlue) {
		t.Errorf("a starting canary must get no traffic; selector = %v", service.Spec.Selector)
	}
	state, err := c.AppSlotState(context.Background(), testNamespace, app)
	if err != nil || state.Canary != SlotGreen || state.CanaryPhase != CanaryStarting {
		t.Errorf("state = %+v, %v; want green starting", state, err)
	}
}

func TestBeginCanary_RefusesTheLiveSlotAndASecondCanary(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	ctx := context.Background()
	if err := c.BeginCanary(ctx, testNamespace, app.Name, app.ID, SlotBlue); err == nil {
		t.Fatal("the slot that serves cannot be a canary")
	}
	if err := c.BeginCanary(ctx, testNamespace, app.Name, app.ID, SlotGreen); err != nil {
		t.Fatal(err)
	}
	if err := c.BeginCanary(ctx, testNamespace, app.Name, app.ID, SlotGreen); !errors.Is(err, ErrCanaryRunning) {
		t.Errorf("a second begin = %v, want ErrCanaryRunning", err)
	}
}

func TestOpenCanary_SplitsTrafficAndCarriesItsHold(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	until := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	openedCanary(t, c, app, until)

	service := readAppService(t, c, app)
	if _, slotted := service.Spec.Selector[slotLabel]; slotted {
		t.Errorf("a live canary selects both slots; selector = %v", service.Spec.Selector)
	}
	if service.Spec.Selector[AppLabelApp] != app.ID {
		t.Errorf("the selector lost the app: %v", service.Spec.Selector)
	}
	if service.Annotations[canaryPhaseAnnotation] != CanaryLive || service.Annotations[liveSlotAnnotation] != string(SlotBlue) {
		t.Errorf("annotations = %v", service.Annotations)
	}
	green := readSlotDeployment(t, c, app, SlotGreen)
	if green.Annotations[canaryUntilAnnotation] != until.Format(time.RFC3339) {
		t.Errorf("canary-until = %q", green.Annotations[canaryUntilAnnotation])
	}
	if _, has := green.Annotations[standbyUntilAnnotation]; has {
		t.Error("a live canary must carry no standby time, or the standby sweep stops it")
	}
}

func TestOpenCanary_RefusesWhatIsNotTheStartingCanary(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	startedCanary(t, c, app, 1)
	ctx := context.Background()
	if err := c.OpenCanary(ctx, testNamespace, app.Name, app.ID, "another-deploy", SlotGreen, time.Now()); err == nil {
		t.Error("a canary running another deploy was opened")
	}
	if err := c.OpenCanary(ctx, testNamespace, app.Name, app.ID, canaryDeployID, SlotBlue, time.Now()); err == nil {
		t.Error("the live slot was opened as a canary")
	}
	if got := readAppService(t, c, app).Spec.Selector[slotLabel]; got != string(SlotBlue) {
		t.Errorf("a refused open moved the selector to %q", got)
	}
}

func TestOpenCanary_RefusesCopiesThatAreNotReady(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	deployedApp(t, c, app)
	service := readAppService(t, c, app)
	if err := setLiveSlot(service, SlotBlue); err != nil {
		t.Fatal(err)
	}
	if _, err := c.clientset.CoreV1().Services(testNamespace).Update(context.Background(), service, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	green.Deployment.Annotations[appDeployAnnotation] = canaryDeployID
	ctx := context.Background()
	if err := c.BeginCanary(ctx, testNamespace, app.Name, app.ID, SlotGreen); err != nil {
		t.Fatal(err)
	}
	if err := c.ApplyAppSlot(ctx, testNamespace, green); err != nil {
		t.Fatal(err)
	}
	if err := c.OpenCanary(ctx, testNamespace, app.Name, app.ID, canaryDeployID, SlotGreen, time.Now()); !errors.Is(err, ErrAppRollout) {
		t.Fatalf("open of copies not ready = %v, want ErrAppRollout", err)
	}
}

func TestCanarySelector_SurvivesARouteRestoreAndARollingApply(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err != nil {
		t.Fatalf("restore: %v", err)
	}
	service := readAppService(t, c, app)
	if _, slotted := service.Spec.Selector[slotLabel]; slotted || service.Annotations[canaryPhaseAnnotation] != CanaryLive {
		t.Errorf("a route restore ended the canary: %v / %v", service.Annotations, service.Spec.Selector)
	}
}

func TestCloseCanary_SendsEverythingBackToTheLiveSlot(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	ctx := context.Background()
	if err := c.CloseCanary(ctx, testNamespace, app.Name, app.ID); err != nil {
		t.Fatalf("CloseCanary: %v", err)
	}
	service := readAppService(t, c, app)
	if service.Spec.Selector[slotLabel] != string(SlotBlue) {
		t.Errorf("selector = %v, want blue only", service.Spec.Selector)
	}
	if _, has := service.Annotations[canarySlotAnnotation]; has {
		t.Errorf("canary annotations stay: %v", service.Annotations)
	}
	if _, has := service.Annotations[canaryPhaseAnnotation]; has {
		t.Errorf("canary annotations stay: %v", service.Annotations)
	}
	if err := c.CloseCanary(ctx, testNamespace, app.Name, app.ID); err != nil {
		t.Errorf("closing twice must be a no-op: %v", err)
	}
	if err := c.DiscardAppSlot(ctx, testNamespace, app.Name, app.ID, SlotGreen); err != nil {
		t.Errorf("discard after close: %v", err)
	}
}

func TestPromote_ScaleThenFlipEndsTheCanaryOnTheNewSlot(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	green := openedCanary(t, c, app, time.Now().Add(time.Hour))
	ctx := context.Background()
	if err := c.ScaleCanary(ctx, testNamespace, app.Name, app.ID, CanaryScale{DeployID: canaryDeployID, Slot: SlotGreen, Replicas: 3}); err != nil {
		t.Fatalf("ScaleCanary: %v", err)
	}
	if got := *readSlotDeployment(t, c, app, SlotGreen).Spec.Replicas; got != 3 {
		t.Fatalf("canary runs %d copies, want 3", got)
	}
	if _, slotted := readAppService(t, c, app).Spec.Selector[slotLabel]; slotted {
		t.Error("traffic must stay split while the canary scales up")
	}
	three := int32(3)
	green.Deployment.Spec.Replicas = &three
	until := time.Now().Add(15 * time.Minute).UTC().Truncate(time.Second)
	if err := c.FlipAppSlot(ctx, testNamespace, green, SlotGreen, until); err != nil {
		t.Fatalf("flip: %v", err)
	}
	service := readAppService(t, c, app)
	if service.Spec.Selector[slotLabel] != string(SlotGreen) || service.Annotations[liveSlotAnnotation] != string(SlotGreen) {
		t.Errorf("service = %v / %v, want green live and selected", service.Annotations, service.Spec.Selector)
	}
	if _, has := service.Annotations[canarySlotAnnotation]; has {
		t.Errorf("the canary record outlived the promote: %v", service.Annotations)
	}
	if _, has := readSlotDeployment(t, c, app, SlotGreen).Annotations[canaryUntilAnnotation]; has {
		t.Error("the promoted slot still carries its canary hold")
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != until.Format(time.RFC3339) {
		t.Errorf("the old slot's standby = %q, want the blue-green window", got)
	}
}

func TestScaleCanary_RefusesWhatIsNotTheCanary(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	ctx := context.Background()
	if err := c.ScaleCanary(ctx, testNamespace, app.Name, app.ID, CanaryScale{DeployID: "other", Slot: SlotGreen, Replicas: 3}); err == nil {
		t.Error("scaled a canary of another deploy")
	}
	if err := c.ScaleCanary(ctx, testNamespace, app.Name, app.ID, CanaryScale{DeployID: canaryDeployID, Slot: SlotBlue, Replicas: 3}); err == nil {
		t.Error("scaled the live slot as a canary")
	}
}

func TestRetireExpiredStandbys_NeverStopsALiveCanary(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	ctx := context.Background()
	// A standby time written by anything else meanwhile must not stop the copies that take a share of traffic.
	if err := c.updateAppDeployment(ctx, testNamespace, AppSlotDeploymentName(app.Name, SlotGreen), func(dep *appsv1.Deployment) error {
		dep.Annotations[standbyUntilAnnotation] = time.Now().Add(-time.Hour).Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RetireExpiredStandbys(ctx, testNamespace, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := *readSlotDeployment(t, c, app, SlotGreen).Spec.Replicas; got != 1 {
		t.Errorf("the standby sweep stopped the canary: %d copies", got)
	}
}

func TestCanaries_ListsEachWithItsHoldAndHealth(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	until := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	openedCanary(t, c, app, until)
	list, err := c.Canaries(context.Background(), testNamespace, time.Now())
	if err != nil || len(list) != 1 {
		t.Fatalf("Canaries = %+v, %v", list, err)
	}
	got := list[0]
	if got.AppID != app.ID || got.AppName != app.Name || got.Slot != SlotGreen || got.DeployID != canaryDeployID ||
		got.Phase != CanaryLive || !got.Until.Equal(until) || got.Problem != "" || got.Since.IsZero() {
		t.Errorf("canary = %+v", got)
	}
}

func TestCanaries_ReportsACanaryWithNoReadyCopyForAMinute(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	ctx := context.Background()
	name := AppSlotDeploymentName(app.Name, SlotGreen)
	dep := readSlotDeployment(t, c, app, SlotGreen)
	dep.Status.AvailableReplicas = 0
	dep.Status.Conditions = []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-2 * time.Minute))}}
	// The tracker, not the client: the reactor that plays the controller would mark it ready again.
	if err := clientset.Tracker().Update(appsv1.SchemeGroupVersion.WithResource("deployments"), dep, testNamespace); err != nil {
		t.Fatal(err)
	}
	list, err := c.Canaries(ctx, testNamespace, time.Now())
	if err != nil || len(list) != 1 || list[0].Problem == "" {
		t.Fatalf("a canary with no ready copy for two minutes: %+v, %v (%s)", list, err, name)
	}
	recent, _ := c.Canaries(ctx, testNamespace, time.Now().Add(-90*time.Second))
	if len(recent) != 1 || recent[0].Problem != "" {
		t.Errorf("thirty seconds without a ready copy is not yet a problem: %+v", recent)
	}
}

func TestAppContainerStates_MarksTheCanarysPods(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	ctx := context.Background()
	for name, slot := range map[string]AppSlot{"live-pod": SlotBlue, "canary-pod": SlotGreen} {
		pod := appPodObject(app, name)
		pod.Labels = withSlotLabel(pod.Labels, slot)
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", RestartCount: 9}}
		if _, err := clientset.CoreV1().Pods(testNamespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	states, err := c.AppContainerStates(ctx, testNamespace, app.ID)
	if err != nil || len(states) != 2 {
		t.Fatalf("states = %+v, %v", states, err)
	}
	for _, state := range states {
		if state.Canary != (state.PodName == "canary-pod") {
			t.Errorf("pod %s: canary = %v", state.PodName, state.Canary)
		}
	}
}

func TestCanaryPhase_EachStepNeedsTheOneBefore(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	startedCanary(t, c, app, 1)
	ctx := context.Background()
	if err := c.ScaleCanary(ctx, testNamespace, app.Name, app.ID, CanaryScale{DeployID: canaryDeployID, Slot: SlotGreen, Replicas: 3}); err == nil {
		t.Error("a starting canary, which takes no traffic yet, was scaled for a promote")
	}
	if err := c.OpenCanary(ctx, testNamespace, app.Name, app.ID, canaryDeployID, SlotGreen, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := c.OpenCanary(ctx, testNamespace, app.Name, app.ID, canaryDeployID, SlotGreen, time.Now()); err == nil {
		t.Error("a live canary was opened again")
	}
}

// A platform that dies right after the Service moved writes nothing more: the hold must be gone by then, or a Service
// recreated later would take the version that serves for a canary.
func TestFlip_TheCanaryHoldIsGoneBeforeTrafficMoves(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	green := openedCanary(t, c, app, time.Now().Add(time.Hour))
	moved := false
	clientset.PrependReactor("update", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		moved = true
		return false, nil, nil
	})
	clientset.PrependReactor("update", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if moved {
			return true, nil, errors.New("the platform died")
		}
		return false, nil, nil
	})
	_ = c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, time.Now().Add(time.Hour))
	if !moved {
		t.Fatal("traffic never moved")
	}
	if _, has := readSlotDeployment(t, c, app, SlotGreen).Annotations[canaryUntilAnnotation]; has {
		t.Error("the slot that serves still claims to be a canary")
	}
}

func TestFlip_AFlipThatNeverMovedLeavesTheCanaryItsHold(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	until := time.Now().Add(time.Hour).UTC()
	green := openedCanary(t, c, app, until)
	clientset.PrependReactor("update", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("api down")
	})
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("the flip reported success")
	}
	if got := readSlotDeployment(t, c, app, SlotGreen).Annotations[canaryUntilAnnotation]; got != until.Format(time.RFC3339) {
		t.Errorf("canary-until = %q after a flip that never moved: the sweep would end a healthy canary", got)
	}
}

func TestAppSlotState_SaysWhenTheAppHasNoService(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	openedCanary(t, c, app, time.Now().Add(time.Hour))
	if state, err := c.AppSlotState(context.Background(), testNamespace, app); err != nil || state.NoService {
		t.Fatalf("state %+v, %v", state, err)
	}
	renamed := *app
	renamed.Name = "renamed"
	if state, err := c.AppSlotState(context.Background(), testNamespace, &renamed); err != nil || !state.NoService {
		t.Fatalf("state %+v, %v: the new name has no Service yet", state, err)
	}
}
