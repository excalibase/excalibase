package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// restarted is a new service over the same stores and cluster: all a restart of the platform, or another replica, has.
func restarted(old *AppDeployService) *AppDeployService {
	fresh := NewAppDeployService(old.apps, old.deploys, old.runtime, old.instances, old.resolver, old.render)
	fresh.SetPlanTiers(old.plans)
	fresh.SetNamespaceQuotaTiers(old.quotaTiers)
	fresh.SetFeatureFlags(old.flags)
	fresh.async = func(f func()) { f() }
	return fresh
}

// EXC-918: the standby is retired from what the cluster says, so a platform that restarts inside the window still
// retires the warm copies at their due time, and never touches the copies that serve.
func TestStandbyRestart_ANewServiceInsideTheWindowKeepsTheWarmCopiesUntilTheyAreDue(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	until := kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue)
	if until.IsZero() {
		t.Fatal("the switch left the old copies no stop time")
	}
	fresh := restarted(svc)
	if got := fresh.RetireExpiredStandbys(context.Background(), until.Add(-time.Minute)); got != 0 {
		t.Fatalf("a restarted platform retired %d standbys inside the window", got)
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Fatal("the warm copies were stopped before their time")
	}
	if got := fresh.RetireExpiredStandbys(context.Background(), until.Add(time.Second)); got != 1 {
		t.Fatalf("the restarted platform retired %d standbys at the due time, want 1", got)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Fatal("the sweep moved or stopped the slot that serves")
	}
}

// The platform was down when the window ended: the first sweep after it comes back stops the copies, however late.
func TestStandbyRestart_AWindowThatEndedWhileTheServiceWasDownIsRetiredOnTheFirstSweep(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	fresh := restarted(svc)
	if got := fresh.RetireExpiredStandbys(context.Background(), time.Now().Add(26*time.Hour)); got != 1 {
		t.Fatalf("retired %d, want 1", got)
	}
	if !kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the warm copies outlived a window that ended while the platform was down")
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Error("the live slot was touched")
	}
	if got := fresh.RetireExpiredStandbys(context.Background(), time.Now().Add(27*time.Hour)); got != 0 {
		t.Errorf("a second sweep retired %d: the retire must not repeat", got)
	}
}

// A switch back inside the window moves the warm copies to the other slot with the same due time; a restart after it
// retires the right slot, and the one that serves now stays.
func TestStandbyRestart_AfterASwitchBackTheRestartedSweepStopsTheOtherSlotOnly(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	if _, err := switchBackResult(svc, app, svc.deploys.(*fakeDeployStore).deploys[0].ID); err != nil {
		t.Fatalf("switch back: %v", err)
	}
	live := kube.LiveSlotOf(testDeployNamespace, app.Name)
	if live != k8s.SlotBlue {
		t.Fatalf("live slot after the switch back is %s", live)
	}
	fresh := restarted(svc)
	if got := fresh.RetireExpiredStandbys(context.Background(), time.Now().Add(26*time.Hour)); got != 1 {
		t.Fatalf("retired %d, want the one warm slot", got)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("the retire moved the live slot")
	}
	if _, running := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotBlue); !running {
		t.Error("the retire removed the copies that serve")
	}
	if !kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen).IsZero() {
		t.Error("the warm slot kept its stop time after the retire")
	}
}
