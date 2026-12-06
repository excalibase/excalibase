package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// switchedApp is an app that deployed blue-green once more, so green serves and the first deploy's copies
// stay warm in blue. It returns the first deploy's id (the standby) and the second's (the live one).
func switchedApp(t *testing.T, flagOn bool) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, string, string) {
	t.Helper()
	svc, deploys, kube, app := blueGreenService(t, flagOn, nil)
	first := deploys.deploys[0].ID
	svc.SetFeatureFlags(featuresWith(true))
	second := secondDeploy(t, svc, app)
	svc.SetFeatureFlags(featuresWith(flagOn))
	kube.Calls = nil
	return svc, deploys, kube, app, first, second.ID
}

func featuresWith(on bool) features.Flags {
	if on {
		return features.NewStatic(features.AppBlueGreen)
	}
	return features.NewStatic()
}

func switchBack(svc *AppDeployService, app *apphost.App, target string) (*apphost.Deploy, error) {
	return svc.SwitchBackApp(context.Background(), app.ProjectID, app.ID, target, apphost.DeployOrigin{Actor: "dev-3"})
}

func TestSwitchBack_SendsTrafficBackToTheWarmCopiesAndStampsTheSlotThatStoppedServing(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	before := time.Now()
	got, err := switchBack(svc, app, first)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != first {
		t.Errorf("answered deploy %q, want the one now serving, %q", got.ID, first)
	}
	if live := kube.LiveSlotOf(testDeployNamespace, app.Name); live != k8s.SlotBlue {
		t.Fatalf("live slot %q, want blue", live)
	}
	until := kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen)
	if until.Before(before.Add(14*time.Minute)) || until.After(time.Now().Add(16*time.Minute)) {
		t.Errorf("the slot that stopped serving stays warm until %v, want about 15 minutes", until)
	}
	if !kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the slot that serves again kept a stop time")
	}
	if called(kube, "Slot:apply") || called(kube, "ApplyAppWorkload:") {
		t.Errorf("a switch back must only flip: %v", kube.Calls)
	}
	serving := deploys.getByID(first).Spec.Report.Strategy
	if serving.Phase != apphost.PhaseStandby || serving.StandbyDeployID != second || serving.SwitchedBackAt == nil ||
		serving.StandbyUntil == nil || !serving.StandbyUntil.Equal(until.UTC()) {
		t.Errorf("serving deploy's strategy report %+v", serving)
	}
	replaced := deploys.getByID(second).Spec.Report.Strategy
	if replaced.Phase != apphost.PhaseRetired {
		t.Errorf("the deploy that stopped serving says %q", replaced.Phase)
	}
}

func TestSwitchBack_CanGoForwardAgainInsideTheNewWindow(t *testing.T) {
	svc, _, kube, app, first, second := switchedApp(t, true)
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatal(err)
	}
	if _, err := switchBack(svc, app, second); err != nil {
		t.Fatalf("forward again: %v", err)
	}
	if live := kube.LiveSlotOf(testDeployNamespace, app.Name); live != k8s.SlotGreen {
		t.Errorf("live slot %q, want green", live)
	}
}

func TestSwitchBack_RefusesWithNoStandbyAndChangesNothing(t *testing.T) {
	cases := map[string]func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error){
		"the flag is off": func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error) {
			svc, _, kube, app, first, _ := switchedApp(t, false)
			_, err := switchBack(svc, app, first)
			return svc, kube, app, first, err
		},
		"a deploy that is not the one in the standby slot": func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error) {
			svc, _, kube, app, _, second := switchedApp(t, true)
			_, err := switchBack(svc, app, second)
			return svc, kube, app, second, err
		},
		"a standby slot that holds no deploy": func(t *testing.T) (*AppDeployService, *k8s.MockClient, *apphost.App, string, error) {
			svc, _, kube, app, first, _ := blueGreenAppWithNoStandby(t)
			_, err := switchBack(svc, app, first)
			return svc, kube, app, first, err
		},
	}
	want := map[string]error{"the flag is off": ErrSwitchBackOff}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			_, kube, app, _, err := run(t)
			expected := want[name]
			if expected == nil {
				expected = ErrSwitchBackNoStandby
			}
			if !errors.Is(err, expected) {
				t.Fatalf("err %v, want %v", err, expected)
			}
			if called(kube, "Slot:flip") {
				t.Errorf("traffic was moved: %v", kube.Calls)
			}
			_ = app
		})
	}
}

func blueGreenAppWithNoStandby(t *testing.T) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, string, string) {
	t.Helper()
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.Calls = nil
	return svc, deploys, kube, app, deploys.deploys[0].ID, ""
}

func (f *fakeDeployStore) edit(id string, change func(*apphost.Deploy)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.deploys {
		if d.ID == id {
			change(d)
		}
	}
}

func TestSwitchBack_AnExpiredWindowIsRefusedEvenWhileTheCopiesStillRun(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	past := time.Now().Add(-time.Minute).UTC()
	deploys.edit(second, func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = &past })
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackExpired) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved after the window ended")
	}
}

func TestSwitchBack_ARetiredOrMissingStandbyReportIsNoStandby(t *testing.T) {
	for name, change := range map[string]func(*apphost.Deploy){
		"retired phase": func(d *apphost.Deploy) { d.Spec.Report.Strategy.Phase = apphost.PhaseRetired },
		"no time":       func(d *apphost.Deploy) { d.Spec.Report.Strategy.StandbyUntil = nil },
		"no strategy":   func(d *apphost.Deploy) { d.Spec.Report.Strategy = nil },
		"no report":     func(d *apphost.Deploy) { d.Spec.Report = nil },
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, first, second := switchedApp(t, true)
			deploys.edit(second, change)
			if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackNoStandby) {
				t.Fatalf("err %v", err)
			}
			if called(kube, "Slot:flip") {
				t.Error("traffic moved")
			}
		})
	}
}

func TestSwitchBack_ABusyAppIsRefusedBeforeAnythingIsRead(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	svc.claimer, svc.deployLeaseWait = busyClaimer{}, 0
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrProjectOperationRunning) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:") {
		t.Errorf("a busy app was touched: %v", kube.Calls)
	}
}

func TestSwitchBack_WaitsForNoUnfinishedDeploy(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackDeployRunning) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved under a running deploy")
	}
}

func TestSwitchBack_RefusesWhenTheTwoVersionsDifferInShape(t *testing.T) {
	svc, deploys, kube, app, first, _ := switchedApp(t, true)
	deploys.edit(first, func(d *apphost.Deploy) { d.Config.Port = d.Config.Port + 1 })
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackShapeDiffers) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved to a version with another shape")
	}
}

func TestSwitchBack_ASuspendedOrgIsRefused(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	guardFor(t, svc, app.ProjectID, suspendedTestOrg)
	if _, err := switchBack(svc, app, first); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:") {
		t.Errorf("a suspended org's app was touched: %v", kube.Calls)
	}
}

func TestSwitchBack_AnUnknownTargetDeployIsNotFound(t *testing.T) {
	svc, deploys, _, app, first, _ := switchedApp(t, true)
	deploys.mu.Lock()
	deploys.deploys = deploys.deploys[:0:0]
	deploys.mu.Unlock()
	if _, err := switchBack(svc, app, first); err == nil {
		t.Fatal("a standby deploy with no record was switched to")
	}
}

func TestSwitchBack_AnAppWithADiskOrNoSlotRuntimeHasNoStandby(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	svc.runtime = runtimeWithoutSlots{svc.runtime}
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("no slot runtime: %v", err)
	}
	svc2, _, kube2, app2, first2, _ := switchedApp(t, true)
	changed := *app2
	changed.Disk = &apphost.AppDisk{Size: "1Gi", MountPath: "/data"}
	svc2.apps.(*fakeAppStoreForDeploy).apps[app2.ProjectID+"/"+app2.ID] = &changed
	if _, err := switchBack(svc2, app2, first2); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("disk: %v", err)
	}
	if called(kube, "Slot:flip") || called(kube2, "Slot:flip") {
		t.Error("traffic moved")
	}
}

func TestSwitchBack_CopiesThatAreGoneAreTheSameAsNoStandby(t *testing.T) {
	svc, deploys, kube, app, first, second := switchedApp(t, true)
	kube.SetSlotError("flip", fmt.Errorf("%w: standby has no ready copies to send traffic to", k8s.ErrAppRollout))
	if _, err := switchBack(svc, app, first); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("err %v", err)
	}
	if phase := deploys.getByID(second).Spec.Report.Strategy.Phase; phase != apphost.PhaseStandby {
		t.Errorf("a refused switch rewrote the report: %q", phase)
	}
}

func TestSwitchBack_ARouteThatStaysStaleAfterTheServiceMovedSaysSo(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	kube.SetSlotError("flip-route", errors.New("ingress refused"))
	_, err := switchBack(svc, app, first)
	if !errors.Is(err, ErrSwitchBackRouteNotWritten) {
		t.Fatalf("err %v", err)
	}
	if live := kube.LiveSlotOf(testDeployNamespace, app.Name); live != k8s.SlotBlue {
		t.Errorf("live %q: the Service did move", live)
	}
}

func TestSwitchBack_AMoveThatLandedWithoutItsStopTimeStillSucceedsAndStampsTheOldSlot(t *testing.T) {
	svc, _, kube, app, first, _ := switchedApp(t, true)
	kube.SetSlotError("flip-after-move", errors.New("deployment update refused"))
	if _, err := switchBack(svc, app, first); err != nil {
		t.Fatalf("err %v: the new version serves, so the switch back succeeded", err)
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen).IsZero() {
		t.Error("the old copies were left with no time to stop")
	}
}

func TestSwitchBack_TheTargetIdMustBeASafeNameBeforeAnythingElse(t *testing.T) {
	svc, _, kube, app, _, _ := switchedApp(t, true)
	if _, err := switchBack(svc, app, ""); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(strings.Join(kube.Calls, ","), "flip") {
		t.Error("traffic moved")
	}
}

func TestBlueGreenDeploy_TheServingDeploysReportNamesTheDeployKeptWarm(t *testing.T) {
	_, deploys, _, _, first, second := switchedApp(t, true)
	strategy := deploys.getByID(second).Spec.Report.Strategy
	if strategy.Phase != apphost.PhaseStandby || strategy.StandbyDeployID != first {
		t.Errorf("report %+v: it must name %s as the deploy a switch back goes to", strategy, first)
	}
}

func TestSwitchBack_AnEmptyIdIsNotTakenForAnEmptyStandbySlot(t *testing.T) {
	svc, _, kube, app, _, _ := blueGreenAppWithNoStandby(t)
	if _, err := switchBack(svc, app, ""); !errors.Is(err, ErrSwitchBackNoStandby) {
		t.Fatalf("err %v", err)
	}
	if called(kube, "Slot:flip") {
		t.Error("traffic moved")
	}
}
