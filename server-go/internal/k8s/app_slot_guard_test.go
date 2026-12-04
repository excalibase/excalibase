package k8s

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const notASlot = AppSlot("purple")

func slotService(t *testing.T, c *Client, app *apphost.App) *corev1.Service {
	t.Helper()
	service, err := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the service: %v", err)
	}
	return service
}

func updateService(t *testing.T, c *Client, service *corev1.Service) {
	t.Helper()
	if _, err := c.clientset.CoreV1().Services(testNamespace).Update(context.Background(), service, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update the service: %v", err)
	}
}

// ownedByAnotherApp relabels a Deployment or Service so that it belongs to some other app.
func ownedByAnotherApp(labels map[string]string) { labels[AppLabelApp] = "another-app-id" }

func TestDiscardAppSlot_ANameThatIsNoSlotDeletesNothing(t *testing.T) {
	c, _, _ := switchedToGreen(t)
	app := fullApp()
	if err := c.DiscardAppSlot(context.Background(), testNamespace, app.Name, app.ID, notASlot); err == nil {
		t.Fatal("a slot that does not exist was accepted")
	}
	readSlotDeployment(t, c, app, SlotBlue)
	readSlotDeployment(t, c, app, SlotGreen)
}

func TestApplyAppService_AServiceWithoutAnnotationsTakesTheLiveSlot(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	deployedApp(t, c, app)
	service := slotService(t, c, app)
	service.Annotations = nil
	updateService(t, c, service)
	desired := mustRender(t, app, newResolver()).Service.DeepCopy()
	desired.Annotations = map[string]string{liveSlotAnnotation: string(SlotGreen)}
	if err := c.applyAppService(context.Background(), testNamespace, desired); err != nil {
		t.Fatalf("apply: %v", err)
	}
	got := slotService(t, c, app)
	if got.Annotations[liveSlotAnnotation] != string(SlotGreen) || got.Spec.Selector[slotLabel] != string(SlotGreen) {
		t.Errorf("live %q, selector %v", got.Annotations[liveSlotAnnotation], got.Spec.Selector)
	}
}

func TestApplyAppWorkload_AServiceNamingNoSlotIsNeverCopiedIntoTheSelector(t *testing.T) {
	c, _, _ := switchedToGreen(t)
	app := fullApp()
	service := slotService(t, c, app)
	service.Annotations[liveSlotAnnotation] = string(notASlot)
	updateService(t, c, service)
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, mustRender(t, app, newResolver())); err == nil {
		t.Fatal("an unknown live slot was accepted")
	}
	if got := slotService(t, c, app).Spec.Selector[slotLabel]; got == string(notASlot) {
		t.Errorf("the selector now names %q and matches no pod", got)
	}
}

func TestDiscardAppSlot_ADeploymentAnotherAppOwnsIsNotDeleted(t *testing.T) {
	c, _, _ := switchedToGreen(t)
	app := fullApp()
	blue := readSlotDeployment(t, c, app, SlotBlue)
	ownedByAnotherApp(blue.Labels)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.DiscardAppSlot(context.Background(), testNamespace, app.Name, app.ID, SlotBlue); err == nil {
		t.Fatal("another app's Deployment was discarded")
	}
	readSlotDeployment(t, c, app, SlotBlue)
}

func TestAdoptBlueSlot_AServiceAnotherAppOwnsIsNotWritten(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	deployedApp(t, c, app)
	service := slotService(t, c, app)
	ownedByAnotherApp(service.Labels)
	updateService(t, c, service)
	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, time.Second); err == nil {
		t.Fatal("adoption wrote onto another app's Service")
	}
	if _, written := slotService(t, c, app).Annotations[liveSlotAnnotation]; written {
		t.Error("the live slot was recorded on another app's Service")
	}
}

func TestAdoptBlueSlot_ADeploymentAnotherAppOwnsIsNotRelabelled(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	deployedApp(t, c, app)
	dep := readDeployment(t, c, app)
	ownedByAnotherApp(dep.Labels)
	delete(dep.Spec.Template.Labels, slotLabel)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, time.Second); err == nil {
		t.Fatal("adoption relabelled another app's Deployment")
	}
	if _, set := readDeployment(t, c, app).Spec.Template.Labels[slotLabel]; set {
		t.Error("another app's pods were relabelled")
	}
}

func TestFlipAppSlot_ATargetAnotherAppOwnsOrOfAnotherVersionIsRefused(t *testing.T) {
	cases := map[string]func(dep *appsv1.Deployment){
		"another app's Deployment":    func(dep *appsv1.Deployment) { ownedByAnotherApp(dep.Labels) },
		"a different version running": func(dep *appsv1.Deployment) { dep.Annotations[appDeployAnnotation] = "some-other-deploy" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			c, app, _ := switchedToGreen(t)
			blueWorkload, _ := mustRender(t, app, newResolver()).IntoSlot(SlotBlue)
			blueWorkload.Deployment.Annotations = map[string]string{appDeployAnnotation: "blue-deploy"}
			blue := readSlotDeployment(t, c, app, SlotBlue)
			if blue.Annotations == nil {
				blue.Annotations = map[string]string{}
			}
			blue.Annotations[appDeployAnnotation] = "blue-deploy"
			change(blue)
			if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := c.FlipAppSlot(context.Background(), testNamespace, blueWorkload, SlotBlue, standbyEnds); err == nil {
				t.Fatal("the flip went ahead")
			}
			if got := slotService(t, c, app).Annotations[liveSlotAnnotation]; got != string(SlotGreen) {
				t.Errorf("traffic moved to %q", got)
			}
		})
	}
}

func TestRetireExpiredStandbys_OneBadSlotDoesNotStopTheRest(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	other := fullAppWithID("second-app-id")
	other.Name = "second"
	deployedApp(t, c, other)
	bad := readDeployment(t, c, other)
	bad.Annotations = map[string]string{standbyUntilAnnotation: "not-a-time"}
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), bad, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	retired, err := c.RetireExpiredStandbys(context.Background(), testNamespace, standbyEnds.Add(time.Hour))
	if err == nil {
		t.Error("the unreadable standby time was swallowed")
	}
	if retired != 1 {
		t.Errorf("retired %d: the good expired standby of %s was held back by the bad one", retired, app.Name)
	}
}

func TestFlipAppSlot_AnOutgoingSlotAnotherAppOwnsStopsTheFlipBeforeTrafficMoves(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	green := readSlotDeployment(t, c, app, SlotGreen)
	ownedByAnotherApp(green.Labels)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), green, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	blue, _ := mustRender(t, app, newResolver()).IntoSlot(SlotBlue)
	if err := c.FlipAppSlot(context.Background(), testNamespace, blue, SlotBlue, standbyEnds); err == nil {
		t.Fatal("the flip went ahead over another app's Deployment")
	}
	if got := slotService(t, c, app).Annotations[liveSlotAnnotation]; got != string(SlotGreen) {
		t.Errorf("traffic moved to %q before the refusal", got)
	}
	if _, marked := readSlotDeployment(t, c, app, SlotGreen).Annotations[standbyUntilAnnotation]; marked {
		t.Error("another app's Deployment was marked as standby")
	}
	if readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation] == "" {
		t.Error("the refused flip left the target without its standby time")
	}
}

func TestApplyAppService_ARecreatedServiceSelectsTheLiveSlotOnly(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	desired := mustRender(t, app, newResolver()).Service.DeepCopy()
	desired.Annotations = map[string]string{liveSlotAnnotation: string(SlotGreen)}
	if err := c.applyAppService(context.Background(), testNamespace, desired); err != nil {
		t.Fatal(err)
	}
	if got := slotService(t, c, app).Spec.Selector[slotLabel]; got != string(SlotGreen) {
		t.Errorf("a new Service selects slot %q, which matches both slots' pods when empty", got)
	}
}
