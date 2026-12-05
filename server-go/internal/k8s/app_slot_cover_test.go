package k8s

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// foreignService relabels the app's Service so that it belongs to another app: every live-slot read refuses it.
func foreignService(t *testing.T, c *Client, app *apphost.App) {
	t.Helper()
	service := slotService(t, c, app)
	ownedByAnotherApp(service.Labels)
	updateService(t, c, service)
}

func failOn(clientset *fake.Clientset, verb, resource string, err error) {
	clientset.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, err
	})
}

func switchedToGreenWithClientset(t *testing.T) (*Client, *fake.Clientset, *apphost.App) {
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
	return c, clientset, app
}

func TestStopSlot_RefusesAnUnknownSlotAndAServiceAnotherAppOwns(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	err := c.StopSlot(context.Background(), testNamespace, app.Name, app.ID, notASlot)
	if err == nil || !strings.Contains(err.Error(), "is not a slot") {
		t.Fatalf("an unknown slot was stopped: %v", err)
	}
	foreignService(t, c, app)
	if err := c.StopSlot(context.Background(), testNamespace, app.Name, app.ID, SlotBlue); err == nil {
		t.Fatal("the live slot could not be read, yet blue was stopped")
	}
	if *readSlotDeployment(t, c, app, SlotBlue).Spec.Replicas == 0 {
		t.Error("blue was stopped although the live slot was unknown")
	}
}

func TestClearStandby_AFailureIsLoggedAndTheSlotKeepsItsTime(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	var out bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(previous)
	c.clearStandby(context.Background(), testNamespace, "no-such-deployment")
	if !strings.Contains(out.String(), "clear the stop time") {
		t.Errorf("the failure was swallowed: %q", out.String())
	}
	if readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation] == "" {
		t.Error("an unrelated failure removed blue's stop time")
	}
}

func TestFlipAppSlot_APolicyThatCannotBeWrittenStopsTheFlipBeforeTrafficMoves(t *testing.T) {
	c, _, green, appName := greenReadyToFlip(t)
	c.dynamicClient.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "ciliumnetworkpolicies", failReactor("policy refused"))
	err := c.FlipAppSlot(context.Background(), testNamespace, green, SlotGreen, standbyEnds)
	if err == nil || errors.Is(err, ErrTrafficMovedRouteNotWritten) {
		t.Fatalf("err %v: a policy failure is a failed flip, not a moved one", err)
	}
	if got := liveOf(t, c, appName); got != SlotBlue {
		t.Errorf("live %q after a flip that failed before the Service moved", got)
	}
}

func TestRetireExpiredStandbys_ASlotThatFailsToReadItsLiveSlotMidSweepIsReportedAndKeepsItsCopies(t *testing.T) {
	c, clientset, app := switchedToGreenWithClientset(t)
	var reads atomic.Int32
	clientset.PrependReactor("get", "services", func(k8stesting.Action) (bool, runtime.Object, error) {
		if reads.Add(1) >= 2 { // the first read passes the sweep's own check; the second is inside the update
			return true, nil, errors.New("api down")
		}
		return false, nil, nil
	})
	n, err := c.RetireExpiredStandbys(context.Background(), testNamespace, standbyEnds.Add(time.Hour))
	if err == nil || n != 0 {
		t.Fatalf("retired %d, %v; the failed slot must be reported, not counted", n, err)
	}
	if *readSlotDeployment(t, c, app, SlotBlue).Spec.Replicas == 0 {
		t.Error("blue was stopped although its live check failed")
	}
}

func TestAppSlotState_RefusesAServiceAnotherAppOwnsAndADeploymentAnotherAppOwns(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue := readSlotDeployment(t, c, app, SlotBlue)
	ownedByAnotherApp(blue.Labels)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AppSlotState(context.Background(), testNamespace, app); !errors.Is(err, ErrAppRollout) {
		t.Fatalf("err %v: another app's Deployment was reported as this app's slot", err)
	}
	foreignService(t, c, app)
	if _, err := c.AppSlotState(context.Background(), testNamespace, app); err == nil {
		t.Fatal("a Service another app owns named the live slot")
	}
}

func TestAppSlotState_AFailedReadOfASlotIsAnError(t *testing.T) {
	c, clientset, app := switchedToGreenWithClientset(t)
	failOn(clientset, "get", "deployments", errors.New("api down"))
	if _, err := c.AppSlotState(context.Background(), testNamespace, app); err == nil || !strings.Contains(err.Error(), "api down") {
		t.Fatalf("err %v: the read failure was hidden", err)
	}
}

func TestMarkStandby_ALiveSlotThatCannotBeReadStampsNothing(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	foreignService(t, c, app)
	if err := c.MarkStandby(context.Background(), testNamespace, app.Name, app.ID, SlotBlue, standbyEnds.Add(time.Hour)); err == nil {
		t.Fatal("stamped without knowing which slot serves")
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != standbyEnds.Format(time.RFC3339) {
		t.Errorf("blue's stop time changed to %q", got)
	}
}

func TestStampUnmarkedStandbys_ListFailureAndPerSlotFailuresAreReported(t *testing.T) {
	c, clientset, app := switchedToGreenWithClientset(t)
	blue := readSlotDeployment(t, c, app, SlotBlue)
	delete(blue.Annotations, standbyUntilAnnotation)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	foreignService(t, c, app)
	n, err := c.StampUnmarkedStandbys(context.Background(), testNamespace, now, time.Minute)
	if err == nil || n != 0 || !strings.Contains(err.Error(), "deployment") {
		t.Fatalf("stamped %d, %v: a slot whose live slot is unknown must be reported", n, err)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != "" {
		t.Errorf("stamped %q without knowing the live slot", got)
	}

	service := slotService(t, c, app)
	service.Labels[AppLabelApp] = app.ID
	updateService(t, c, service)
	failOn(clientset, "update", "deployments", errors.New("write refused"))
	n, err = c.StampUnmarkedStandbys(context.Background(), testNamespace, now, time.Minute)
	if err == nil || n != 0 || !strings.Contains(err.Error(), "write refused") {
		t.Fatalf("stamped %d, %v: a refused write must be reported and not counted", n, err)
	}
}

func TestStampUnmarkedStandbys_ListFailureIsAnError(t *testing.T) {
	c, clientset := newLifecycleFakeClient()
	failOn(clientset, "list", "deployments", errors.New("api down"))
	if n, err := c.StampUnmarkedStandbys(context.Background(), testNamespace, standbyEnds, time.Minute); err == nil || n != 0 {
		t.Fatalf("stamped %d, %v", n, err)
	}
}

func TestStampIfUnmarked_KeepsATimeAlreadyThereAndCreatesTheAnnotationsWhenNoneExist(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blueName := AppSlotDeploymentName(app.Name, SlotBlue)
	later := standbyEnds.Add(5 * time.Hour)
	if err := c.stampIfUnmarked(context.Background(), testNamespace, blueName, later); err != nil {
		t.Fatal(err)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != standbyEnds.Format(time.RFC3339) {
		t.Fatalf("a time written since the list was read was overwritten: %q", got)
	}
	blue := readSlotDeployment(t, c, app, SlotBlue)
	blue.Annotations = nil
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.stampIfUnmarked(context.Background(), testNamespace, blueName, later); err != nil {
		t.Fatal(err)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != later.Format(time.RFC3339) {
		t.Errorf("stamped %q, want %s", got, later.Format(time.RFC3339))
	}
}

func TestMarkStandby_AnAppWithoutAnnotationsGetsThem(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue := readSlotDeployment(t, c, app, SlotBlue)
	blue.Annotations = nil
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	until := standbyEnds.Add(time.Hour)
	if err := c.MarkStandby(context.Background(), testNamespace, app.Name, app.ID, SlotBlue, until); err != nil {
		t.Fatal(err)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != until.Format(time.RFC3339) {
		t.Errorf("stamped %q", got)
	}
}

func TestOtherSlot_IsTheSlotThatIsNotGiven(t *testing.T) {
	if OtherSlot(SlotBlue) != SlotGreen || OtherSlot(SlotGreen) != SlotBlue {
		t.Errorf("blue -> %q, green -> %q", OtherSlot(SlotBlue), OtherSlot(SlotGreen))
	}
}
