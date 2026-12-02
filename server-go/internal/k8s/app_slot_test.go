package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
)

const greenDeployID = "deploy-green"

// withGreenLive deploys the app, copies its Deployment into the green slot as the version
// that serves, and points the Service at it: the state a blue-green switch leaves behind.
func withGreenLive(t *testing.T, c *Client, app *apphost.App) *appsv1.Deployment {
	t.Helper()
	deployedApp(t, c, app)
	ctx := context.Background()
	green := readDeployment(t, c, app).DeepCopy()
	green.Name, green.ResourceVersion = AppSlotDeploymentName(app.Name, SlotGreen), ""
	green.Annotations = map[string]string{appDeployAnnotation: greenDeployID}
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Create(ctx, green, metav1.CreateOptions{}); err != nil {
		t.Fatalf("create the green slot: %v", err)
	}
	service, err := c.clientset.CoreV1().Services(testNamespace).Get(ctx, AppServiceName(app.Name), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the service: %v", err)
	}
	service.Annotations = map[string]string{liveSlotAnnotation: string(SlotGreen)}
	if _, err := c.clientset.CoreV1().Services(testNamespace).Update(ctx, service, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("point the service at green: %v", err)
	}
	return green
}

func readSlotDeployment(t *testing.T, c *Client, app *apphost.App, slot AppSlot) *appsv1.Deployment {
	t.Helper()
	dep, err := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), AppSlotDeploymentName(app.Name, slot), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read the %s slot: %v", slot, err)
	}
	return dep
}

func TestAppSlotDeploymentName_GreenCannotBeAnotherAppsPrimary(t *testing.T) {
	if got := AppSlotDeploymentName("web", SlotBlue); got != AppObjectName("web") {
		t.Errorf("blue = %q, want the primary name %q", got, AppObjectName("web"))
	}
	green := AppSlotDeploymentName("web", SlotGreen)
	if strings.HasPrefix(green, appObjectPrefix) {
		t.Errorf("green %q starts with %q, so an app named web-green would own the same name", green, appObjectPrefix)
	}
	if green == AppObjectName("web-green") {
		t.Errorf("green slot of web collides with the primary of web-green: %q", green)
	}
}

func TestLiveSlot_DefaultsToBlueOnlyWhereNothingIsRecorded(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	if slot, err := c.liveSlot(context.Background(), testNamespace, app.Name); err != nil || slot != SlotBlue {
		t.Fatalf("an app with no service: slot %q, err %v; want blue", slot, err)
	}
	deployedApp(t, c, app)
	if slot, err := c.liveSlot(context.Background(), testNamespace, app.Name); err != nil || slot != SlotBlue {
		t.Fatalf("an app never switched: slot %q, err %v; want blue", slot, err)
	}
}

func TestLiveSlot_ReadsGreenAndRefusesAnUnknownSlot(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	withGreenLive(t, c, app)
	if slot, err := c.liveSlot(context.Background(), testNamespace, app.Name); err != nil || slot != SlotGreen {
		t.Fatalf("slot %q, err %v; want green", slot, err)
	}
	service, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	service.Annotations[liveSlotAnnotation] = "purple"
	if _, err := c.clientset.CoreV1().Services(testNamespace).Update(context.Background(), service, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if slot, err := c.liveSlot(context.Background(), testNamespace, app.Name); err == nil {
		t.Fatalf("an unknown slot must fail, got %q", slot)
	}
}

func TestResumeAppWorkload_BringsBackTheLiveSlotAndLeavesTheOtherStopped(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	withGreenLive(t, c, app)
	if err := c.PauseAppWorkload(context.Background(), testNamespace, app.ID); err != nil {
		t.Fatalf("pause: %v", err)
	}

	if err := c.ResumeAppWorkload(context.Background(), testNamespace, app.ID, app.Name, app.Tier, time.Second); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got := *readSlotDeployment(t, c, app, SlotGreen).Spec.Replicas; got != 3 {
		t.Errorf("the live green slot runs %d replicas, want 3", got)
	}
	if got := *readSlotDeployment(t, c, app, SlotBlue).Spec.Replicas; got != 0 {
		t.Errorf("the standby blue slot runs %d replicas after a resume, want 0", got)
	}
}

func TestPausedAppReplicasAndImages_ReadTheLiveSlot(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	green := withGreenLive(t, c, app)
	green.Spec.Template.Spec.Containers[0].Image = "registry.example.com/green@sha256:" + strings.Repeat("a", 64)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), green, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.PauseAppWorkload(context.Background(), testNamespace, app.ID); err != nil {
		t.Fatalf("pause: %v", err)
	}

	images, err := c.PausedAppImages(context.Background(), testNamespace, app.ID, app.Name)
	if err != nil || len(images) == 0 || !strings.Contains(images[len(images)-1], "/green@") {
		t.Fatalf("PausedAppImages = %v, %v; want the green slot's image", images, err)
	}
	if replicas, err := c.PausedAppReplicas(context.Background(), testNamespace, app.ID, app.Name); err != nil || replicas != 3 {
		t.Fatalf("PausedAppReplicas = %d, %v", replicas, err)
	}
}

func TestLiveAppDeployAndAppliedLimits_ReadTheLiveSlot(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	app := fullApp()
	green := withGreenLive(t, c, app)
	limitDenoEgress(green, DenoRuntimeSpec{EgressBitsPerSecond: 8_000_000})
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), green, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if id, err := c.LiveAppDeploy(context.Background(), testNamespace, app); err != nil || id != greenDeployID {
		t.Fatalf("LiveAppDeploy = %q, %v; want %q", id, err, greenDeployID)
	}
	limits, ok, err := c.AppliedLimits(context.Background(), testNamespace, app)
	if err != nil || !ok || limits.EgressBitsPerSecond != 8_000_000 {
		t.Fatalf("AppliedLimits = %+v, %v, %v; want the green slot's cap", limits, ok, err)
	}
}

func TestApplyAppLimits_CapsBothSlotsSoASwitchBackIsCappedToo(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	withGreenLive(t, c, app)

	err := c.ApplyAppLimits(context.Background(), testNamespace, app, config.PlanLimits{EgressBitsPerSecond: 4_000_000}, testRoute)
	if err != nil {
		t.Fatalf("ApplyAppLimits: %v", err)
	}
	for _, slot := range []AppSlot{SlotBlue, SlotGreen} {
		dep := readSlotDeployment(t, c, app, slot)
		if dep.Spec.Template.Annotations[egressBandwidthAnnotation] == "" {
			t.Errorf("the %s slot carries no cap", slot)
		}
	}
}

func TestApplyAppWorkload_RefusesToOverwriteAnotherAppsDeployment(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	mine, other := minimalApp(), minimalApp()
	other.ID, other.Name = "other-app-id", "web-other"
	deployedApp(t, c, other)

	mine.Name = other.Name // the same object name, a different app
	err := c.ApplyAppWorkload(context.Background(), testNamespace, mustRender(t, mine, newResolver()))
	if err == nil {
		t.Fatal("a deploy over a Deployment another app owns must fail")
	}
	if _, getErr := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), AppObjectName(other.Name), metav1.GetOptions{}); apierrors.IsNotFound(getErr) {
		t.Fatal("the other app's Deployment is gone")
	}
	dep := readDeployment(t, c, other)
	if dep.Labels[AppLabelApp] != other.ID {
		t.Errorf("the other app's Deployment now belongs to %q", dep.Labels[AppLabelApp])
	}
}
