package k8s

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestMarkStandby_StampsTheSlotThatDoesNotServe(t *testing.T) {
	c, app, _ := switchedToGreen(t) // blue is the standby, with standbyEnds
	later := standbyEnds.Add(2 * time.Hour)
	if err := c.MarkStandby(context.Background(), testNamespace, app.Name, app.ID, SlotBlue, later); err != nil {
		t.Fatal(err)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != later.Format(time.RFC3339) {
		t.Fatalf("standby %q, want %s", got, later.Format(time.RFC3339))
	}
}

func TestMarkStandby_RefusesTheSlotThatServesAndAnUnknownSlot(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	if err := c.MarkStandby(context.Background(), testNamespace, app.Name, app.ID, SlotGreen, standbyEnds); err == nil {
		t.Error("the slot that serves was given a time to stop")
	}
	if err := c.MarkStandby(context.Background(), testNamespace, app.Name, app.ID, AppSlot("red"), standbyEnds); err == nil {
		t.Error("an unknown slot was stamped")
	}
	if got := readSlotDeployment(t, c, app, SlotGreen).Annotations[standbyUntilAnnotation]; got != "" {
		t.Errorf("the serving slot carries %q", got)
	}
}

func TestMarkStandby_RefusesAnotherAppsDeployment(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue := readSlotDeployment(t, c, app, SlotBlue)
	ownedByAnotherApp(blue.Labels)
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := c.MarkStandby(context.Background(), testNamespace, app.Name, app.ID, SlotBlue, standbyEnds); err == nil {
		t.Fatal("stamped a Deployment another app owns")
	}
}

func TestStampUnmarkedStandbys_GivesAnOrphanedStandbyATimeAndLeavesTheRest(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue := readSlotDeployment(t, c, app, SlotBlue)
	delete(blue.Annotations, standbyUntilAnnotation) // a flip that moved traffic but never wrote the time
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	n, err := c.StampUnmarkedStandbys(context.Background(), testNamespace, now, 15*time.Minute)
	if err != nil || n != 1 {
		t.Fatalf("stamped %d, %v", n, err)
	}
	if got := readSlotDeployment(t, c, app, SlotBlue).Annotations[standbyUntilAnnotation]; got != now.Add(15*time.Minute).Format(time.RFC3339) {
		t.Errorf("stamped %q", got)
	}
	if got := readSlotDeployment(t, c, app, SlotGreen).Annotations[standbyUntilAnnotation]; got != "" {
		t.Errorf("the serving slot was stamped: %q", got)
	}
	if n, _ := c.StampUnmarkedStandbys(context.Background(), testNamespace, now, 15*time.Minute); n != 0 {
		t.Errorf("a slot that has a time was stamped again: %d", n)
	}
}

func TestStampUnmarkedStandbys_LeavesAStoppedSlotAlone(t *testing.T) {
	c, app, _ := switchedToGreen(t)
	blue := readSlotDeployment(t, c, app, SlotBlue)
	delete(blue.Annotations, standbyUntilAnnotation)
	zero := int32(0)
	blue.Spec.Replicas = &zero
	if _, err := c.clientset.AppsV1().Deployments(testNamespace).Update(context.Background(), blue, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.StampUnmarkedStandbys(context.Background(), testNamespace, standbyEnds, time.Minute); n != 0 {
		t.Errorf("stamped a slot that runs nothing: %d", n)
	}
}
