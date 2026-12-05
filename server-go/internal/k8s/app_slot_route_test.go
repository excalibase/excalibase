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
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func greenReadyToFlip(t *testing.T) (*Client, *fake.Clientset, *AppWorkload, string) {
	t.Helper()
	c, clientset := newLifecycleFakeClient()
	convergeSlots(clientset)
	app := fullApp()
	adoptedBlue(t, c, app)
	green, _ := mustRender(t, app, newResolver()).IntoSlot(SlotGreen)
	if err := c.ApplyAppSlot(context.Background(), testNamespace, green); err != nil {
		t.Fatal(err)
	}
	return c, clientset, green, app.Name
}

func TestFlipAppSlot_ARouteThatFailsAfterTheServiceMovedSaysTrafficMovedAndKeepsTheOldCopiesMarked(t *testing.T) {
	c, clientset, green, appName := greenReadyToFlip(t)
	// The target carries a standby time from an earlier switch; the flip strips it, and must not put it back
	// once traffic has moved: the slot serves now and the sweep would stop it.
	if err := c.updateAppDeployment(context.Background(), testNamespace, green.Deployment.Name, func(dep *appsv1.Deployment) error {
		dep.Annotations[standbyUntilAnnotation] = standbyEnds.Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clientset.PrependReactor("*", "ingresses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("ingress refused")
	})
	err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds)
	if !errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Fatalf("err %v: the caller cannot tell that the Service moved", err)
	}
	svc, _ := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(appName), metav1.GetOptions{})
	if svc.Annotations[liveSlotAnnotation] != string(SlotGreen) {
		t.Fatal("setup: the Service did not move")
	}
	if got := readNamedDeployment(t, c, green.Deployment.Name).Annotations[standbyUntilAnnotation]; got != "" {
		t.Errorf("the slot that serves was given back a stop time %q", got)
	}
	if got := readNamedDeployment(t, c, AppSlotDeploymentName(appName, SlotBlue)).Annotations[standbyUntilAnnotation]; got == "" {
		t.Error("the old copies were left with no stop time")
	}
}

func TestFlipAppSlot_AFailureBeforeTheServiceMovedStillPutsTheStandbyBackAndIsNotTheMovedError(t *testing.T) {
	c, clientset, green, appName := greenReadyToFlip(t)
	clientset.PrependReactor("update", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("service refused")
	})
	err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds)
	if err == nil || errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Fatalf("err %v", err)
	}
	if got := liveOf(t, c, appName); got != SlotBlue {
		t.Errorf("live %s", got)
	}
}

func liveOf(t *testing.T, c *Client, appName string) AppSlot {
	t.Helper()
	svc, err := c.clientset.CoreV1().Services(testNamespace).Get(context.Background(), AppServiceName(appName), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	slot, err := parseLiveSlot(svc.Annotations[liveSlotAnnotation])
	if err != nil {
		t.Fatal(err)
	}
	return slot
}

// The sweep takes no lease: it may stamp the target between the strip and the Service move.
func TestFlipAppSlot_AStopTimeTheSweepStampsOnTheTargetMidFlipIsStrippedAgain(t *testing.T) {
	c, clientset, green, _ := greenReadyToFlip(t)
	stamped := false
	clientset.PrependReactor("update", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		if !stamped {
			stamped = true
			stampViaTracker(t, clientset, green.Deployment.Name)
		}
		return false, nil, nil
	})
	if err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds); err != nil {
		t.Fatal(err)
	}
	if !stamped {
		t.Fatal("setup: the Service was never updated")
	}
	if got := readNamedDeployment(t, c, green.Deployment.Name).Annotations[standbyUntilAnnotation]; got != "" {
		t.Errorf("the slot that serves kept the stop time %q", got)
	}
	if n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, standbyEnds.Add(time.Hour)); err != nil || n != 1 {
		t.Errorf("retired %d, %v: only the old slot may stop", n, err)
	}
	if *readNamedDeployment(t, c, green.Deployment.Name).Spec.Replicas == 0 {
		t.Error("the sweep stopped the slot that serves")
	}
}

// The sweep decides from a list, then writes; the Service may move in between.
func TestRetireExpiredStandbys_ASlotThatTookTrafficAfterTheSweepReadTheServiceIsNotStopped(t *testing.T) {
	c, clientset, green, appName := greenReadyToFlip(t)
	if err := c.MarkStandby(context.Background(), testNamespace, appName, green.Deployment.Labels[AppLabelApp], SlotGreen, standbyEnds); err != nil {
		t.Fatal(err)
	}
	moved := false
	clientset.PrependReactor("get", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if moved || action.(k8stesting.GetAction).GetName() != green.Deployment.Name {
			return false, nil, nil
		}
		moved = true
		tracker := clientset.Tracker()
		gvr := corev1.SchemeGroupVersion.WithResource("services")
		obj, err := tracker.Get(gvr, testNamespace, AppServiceName(appName))
		if err != nil {
			t.Errorf("setup: %v", err)
			return false, nil, nil
		}
		svc := obj.(*corev1.Service).DeepCopy()
		svc.Annotations[liveSlotAnnotation] = string(SlotGreen)
		if err := tracker.Update(gvr, svc, testNamespace); err != nil {
			t.Errorf("setup: %v", err)
		}
		return false, nil, nil
	})
	if n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, standbyEnds.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("retired %d, %v", n, err)
	}
	if !moved {
		t.Fatal("setup: the sweep never wrote the slot")
	}
	if *readNamedDeployment(t, c, green.Deployment.Name).Spec.Replicas == 0 {
		t.Error("the slot that took traffic mid-sweep was stopped")
	}
}

func readNamedDeployment(t *testing.T, c *Client, name string) *appsv1.Deployment {
	t.Helper()
	dep, err := c.clientset.AppsV1().Deployments(testNamespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return dep
}

// stampViaTracker writes a standby time straight into the cluster state, as another process would: a client
// call from inside a reactor would wait on the fake's own lock.
func stampViaTracker(t *testing.T, clientset *fake.Clientset, name string) {
	t.Helper()
	gvr := appsv1.SchemeGroupVersion.WithResource("deployments")
	obj, err := clientset.Tracker().Get(gvr, testNamespace, name)
	if err != nil {
		t.Errorf("setup: %v", err)
		return
	}
	dep := obj.(*appsv1.Deployment).DeepCopy()
	dep.Annotations[standbyUntilAnnotation] = standbyEnds.Format(time.RFC3339)
	if err := clientset.Tracker().Update(gvr, dep, testNamespace); err != nil {
		t.Errorf("setup: %v", err)
	}
}

func TestStopSlot_StopsTheSlotThatDoesNotServeAndRefusesTheOneThatDoes(t *testing.T) {
	c, app, _ := switchedToGreen(t) // blue is warm, green serves
	if err := c.StopSlot(context.Background(), testNamespace, app.Name, app.ID, SlotGreen); err == nil {
		t.Fatal("the slot that serves was stopped")
	}
	if got := *readSlotDeployment(t, c, app, SlotGreen).Spec.Replicas; got == 0 {
		t.Fatal("the serving slot runs nothing")
	}
	if err := c.StopSlot(context.Background(), testNamespace, app.Name, app.ID, SlotBlue); err != nil {
		t.Fatal(err)
	}
	blue := readSlotDeployment(t, c, app, SlotBlue)
	if *blue.Spec.Replicas != 0 || blue.Annotations[standbyUntilAnnotation] != "" {
		t.Errorf("blue replicas %d, standby %q", *blue.Spec.Replicas, blue.Annotations[standbyUntilAnnotation])
	}
	if err := c.StopSlot(context.Background(), testNamespace, app.Name, "another-app", SlotBlue); err == nil {
		t.Error("another app's slot was stopped")
	}
}
