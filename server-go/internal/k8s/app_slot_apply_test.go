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

func secretRefNames(dep *appsv1.Deployment) map[string]bool {
	names := map[string]bool{}
	for _, env := range dep.Spec.Template.Spec.Containers[0].Env {
		if env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil {
			names[env.ValueFrom.SecretKeyRef.Name] = true
		}
	}
	return names
}

func TestIntoSlot_GreenOwnsItsNamesSecretsAndSelector(t *testing.T) {
	workload := mustRender(t, fullApp(), newResolver())
	workload.PullSecret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: AppPullSecretName("web"), Namespace: testNamespace}}
	workload.Deployment.Spec.Template.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: AppPullSecretName("web")}}

	green, err := workload.IntoSlot(SlotGreen)
	if err != nil {
		t.Fatalf("IntoSlot: %v", err)
	}
	name := AppSlotDeploymentName("web", SlotGreen)
	if green.Deployment.Name != name || green.EnvSecret.Name != name+appEnvSecretSuffix || green.PullSecret.Name != name+appPullSecretSuffix {
		t.Fatalf("names = %q %q %q", green.Deployment.Name, green.EnvSecret.Name, green.PullSecret.Name)
	}
	refs := secretRefNames(green.Deployment)
	if len(refs) != 1 || !refs[name+appEnvSecretSuffix] {
		t.Errorf("env secret refs = %v, want only the green Secret", refs)
	}
	if pulls := green.Deployment.Spec.Template.Spec.ImagePullSecrets; len(pulls) != 1 || pulls[0].Name != name+appPullSecretSuffix {
		t.Errorf("image pull secrets = %v", pulls)
	}
	if green.Deployment.Spec.Selector.MatchLabels[slotLabel] != string(SlotGreen) ||
		green.Deployment.Spec.Template.Labels[slotLabel] != string(SlotGreen) {
		t.Errorf("green must select and label its pods by slot")
	}
	if workload.Deployment.Name != AppObjectName("web") || workload.EnvSecret.Name != AppEnvSecretName("web") {
		t.Error("IntoSlot changed the workload it was called on")
	}
}

func TestIntoSlot_BlueKeepsItsNamesAndLabelsItsPods(t *testing.T) {
	workload := mustRender(t, fullApp(), newResolver())
	blue, err := workload.IntoSlot(SlotBlue)
	if err != nil {
		t.Fatalf("IntoSlot: %v", err)
	}
	if blue.Deployment.Name != AppObjectName("web") || blue.EnvSecret.Name != AppEnvSecretName("web") {
		t.Errorf("blue renamed: %q %q", blue.Deployment.Name, blue.EnvSecret.Name)
	}
	if _, selected := blue.Deployment.Spec.Selector.MatchLabels[slotLabel]; selected {
		t.Error("blue's Deployment selector is immutable and must not gain the slot")
	}
	if blue.Deployment.Spec.Template.Labels[slotLabel] != string(SlotBlue) {
		t.Error("blue's pods must carry the blue slot label")
	}
}

func TestIntoSlot_RefusesAnAppWithADisk(t *testing.T) {
	workload := mustRender(t, fullApp(), newResolver())
	workload.Disk = &corev1.PersistentVolumeClaim{}
	if _, err := workload.IntoSlot(SlotGreen); err == nil {
		t.Fatal("an app with a disk has one writer and cannot run in two slots")
	}
}

// adoptedBlue deploys the app the old way, then adopts it: its pods carry the slot label and the Service names blue.
func adoptedBlue(t *testing.T, c *Client, app *apphost.App) {
	t.Helper()
	deployedApp(t, c, app)
	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, time.Second); err != nil {
		t.Fatalf("adopt: %v", err)
	}
}

func TestAdoptBlueSlot_LabelsTheRunningPodsAndRecordsBlueAsLive(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	deployedApp(t, c, app)
	dep := readDeployment(t, c, app)
	delete(dep.Spec.Template.Labels, slotLabel) // an app deployed before slots existed
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, time.Second); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	if got := readDeployment(t, c, app).Spec.Template.Labels[slotLabel]; got != string(SlotBlue) {
		t.Errorf("pod label = %q, want blue", got)
	}
	service, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if service.Annotations[liveSlotAnnotation] != string(SlotBlue) || service.Spec.Selector[slotLabel] != string(SlotBlue) {
		t.Errorf("service = %v / %v, want blue recorded and selected", service.Annotations, service.Spec.Selector)
	}
	if err := c.AdoptBlueSlot(context.Background(), testNamespace, app, time.Second); err != nil {
		t.Errorf("adopting twice must be a no-op: %v", err)
	}
}

func TestApplyAppSlot_RunsGreenBesideBlueAndTouchesNothingShared(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	before, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	next := *app
	next.Image = "registry.example.com/web:v2"
	workload, err := RenderAppWorkload(testNamespace, &next, newResolver(), testRenderOptions)
	if err != nil {
		t.Fatal(err)
	}
	green, err := workload.IntoSlot(SlotGreen)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatalf("ApplyAppSlot: %v", err)
	}
	if got := readSlotDeployment(t, c, app, SlotGreen).Spec.Template.Spec.Containers[0].Image; got != next.Image {
		t.Errorf("green runs %q", got)
	}
	after, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if after.Spec.Selector[slotLabel] != string(SlotBlue) || after.Annotations[liveSlotAnnotation] != string(SlotBlue) || after.ResourceVersion != before.ResourceVersion {
		t.Error("applying the idle slot must not move the Service")
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Spec.Template.Spec.Containers[0].Image; got == next.Image {
		t.Error("blue was changed by applying green")
	}
	secret, err := c.clientset.CoreV1().Secrets(testNamespace).Get(context.Background(), AppSlotDeploymentName(app.Name, SlotGreen)+appEnvSecretSuffix, metav1.GetOptions{})
	if err != nil || len(secret.OwnerReferences) != 1 || secret.OwnerReferences[0].Name != AppSlotDeploymentName(app.Name, SlotGreen) {
		t.Errorf("green's Secret = %v, %v; want one owned by the green Deployment", secret, err)
	}
	if _, err := c.clientset.CoreV1().Secrets(testNamespace).Get(context.Background(), AppEnvSecretName(app.Name), metav1.GetOptions{}); err != nil {
		t.Errorf("blue's Secret must stay: %v", err)
	}
}

func TestFlipAppSlot_MovesTheServiceAndMarksTheOldSlotStandby(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	workload := mustRender(t, app, newResolver())
	green, _ := workload.IntoSlot(SlotGreen)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, until); err != nil {
		t.Fatalf("flip: %v", err)
	}
	service, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if service.Spec.Selector[slotLabel] != string(SlotGreen) || service.Annotations[liveSlotAnnotation] != string(SlotGreen) {
		t.Errorf("service = %v / %v", service.Annotations, service.Spec.Selector)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != until.Format(time.RFC3339) {
		t.Errorf("standby-until on the old slot = %q", got)
	}
	if got := *readSlotDeployment(t, c, app, SlotBlue).Spec.Replicas; got != 3 {
		t.Errorf("the old slot must stay warm, runs %d", got)
	}
}

func TestApplyAppWorkload_AnAdoptedAppKeepsItsSlotSelector(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	if err := c.RestoreAppRoute(context.Background(), testNamespace, app, testRoute); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if err := c.ApplyAppWorkload(context.Background(), testNamespace, mustRender(t, app, newResolver())); err != nil {
		t.Fatalf("apply: %v", err)
	}
	service, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(app.Name), metav1.GetOptions{})
	if service.Spec.Selector[slotLabel] != string(SlotBlue) {
		t.Errorf("a route restore or a rolling apply reset the selector to %v, sending traffic to both slots", service.Spec.Selector)
	}
}

func TestRetireExpiredStandbys_ScalesOnlyTheOnesPastTheirTime(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, until); err != nil {
		t.Fatal(err)
	}

	if n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, until.Add(-time.Minute)); err != nil || n != 0 {
		t.Fatalf("before the time: retired %d, %v", n, err)
	}
	if got := *readSlotDeployment(t, c, app, SlotBlue).Spec.Replicas; got != 3 {
		t.Fatalf("retired early: %d replicas", got)
	}
	if n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, until.Add(time.Second)); err != nil || n != 1 {
		t.Fatalf("after the time: retired %d, %v", n, err)
	}
	blue := readSlotDeployment(t, c, app, SlotBlue)
	if *blue.Spec.Replicas != 0 {
		t.Errorf("the standby still runs %d replicas", *blue.Spec.Replicas)
	}
	if got := *readSlotDeployment(t, c, app, SlotGreen).Spec.Replicas; got != 3 {
		t.Errorf("the live slot was scaled: %d", got)
	}
}

func TestDiscardAppSlot_RemovesTheIdleSlotAndItsSecrets(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}

	if err := c.DiscardAppSlot(context.Background(), testNamespace, app.Name, app.ID, SlotGreen); err != nil {
		t.Fatalf("discard: %v", err)
	}
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), AppSlotDeploymentName(app.Name, SlotGreen), metav1.GetOptions{}); err == nil {
		t.Error("the green Deployment is still there")
	}
	if _, err := c.clientset.CoreV1().Secrets(testNamespace).Get(context.Background(), green.EnvSecret.Name, metav1.GetOptions{}); err == nil {
		t.Error("the green Secret is still there")
	}
	if err := c.DiscardAppSlot(context.Background(), testNamespace, app.Name, app.ID, SlotBlue); err == nil {
		t.Error("discarding the live slot must fail")
	}
}

func TestRetireExpiredStandbys_NeverStopsTheSlotThatServes(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	convergeOnUpdate(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	dep := readDeployment(t, c, app)
	dep.Annotations[standbyUntilAnnotation] = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC).Format(time.RFC3339)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), dep, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)); err != nil || n != 0 {
		t.Fatalf("retired %d, %v; the live slot must never be stopped", n, err)
	}
	if got := *readDeployment(t, c, app).Spec.Replicas; got != 3 {
		t.Errorf("the live slot runs %d replicas", got)
	}
}
