package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func greenName(app *apphost.App) string { return k8s.AppSlotDeploymentName(app.Name, k8s.SlotGreen) }

// blueGreenService is a deploy service whose app asks for blue-green and has already been deployed once.
func blueGreenService(t *testing.T, flagOn bool, mutate func(*apphost.App)) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App) {
	t.Helper()
	app := sampleDeployApp()
	app.DeployStrategy = apphost.StrategyBlueGreen
	if mutate != nil {
		mutate(app)
	}
	svc, deploys, kube := newDeployTestService(t, app)
	if flagOn {
		svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen))
	}
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = int32(app.Replicas)
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatalf("first deploy: %v", err)
	}
	kube.Calls = nil
	return svc, deploys, kube, app
}

func secondDeploy(t *testing.T, svc *AppDeployService, app *apphost.App) *apphost.Deploy {
	t.Helper()
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-2")
	if err != nil {
		t.Fatalf("second deploy: %v", err)
	}
	return deploy
}

func called(kube *k8s.MockClient, prefix string) bool {
	return slices.ContainsFunc(kube.Calls, func(call string) bool { return strings.HasPrefix(call, prefix) })
}

func TestBlueGreen_TheNewVersionRunsInTheIdleSlotAndOneFlipMovesTraffic(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	before := time.Now()
	returned := secondDeploy(t, svc, app)
	deploy := deploys.getByID(returned.ID)

	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("status %q: %s", deploy.Status, deploy.FailureReason)
	}
	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotGreen {
		t.Fatalf("live slot %q, want green", got)
	}
	if id, ok := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !ok || id != deploy.ID {
		t.Errorf("green runs %q (exists %v), want this deploy", id, ok)
	}
	if called(kube, "ApplyAppWorkload:") {
		t.Error("the serving copy was applied over; the new version must run beside it")
	}
	if !slices.Contains(kube.Calls, "WaitForAppRollout:"+testDeployNamespace+"/"+greenName(app)) {
		t.Errorf("never waited for the green copies: %v", kube.Calls)
	}
	until := kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue)
	if until.Before(before.Add(14*time.Minute)) || until.After(time.Now().Add(16*time.Minute)) {
		t.Errorf("the old copies stay warm until %v, want about 15 minutes", until)
	}
	report := deploy.Spec.Report
	if report == nil || report.Strategy == nil || report.Strategy.Kind != apphost.StrategyBlueGreen || report.Strategy.Phase != apphost.PhaseStandby ||
		report.Strategy.StandbyUntil == nil || !report.Strategy.StandbyUntil.Equal(until.UTC()) {
		t.Fatalf("report %+v", report)
	}
}

func TestBlueGreen_TheFlipComesAfterTheNewCopiesAreReady(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotBlue {
			t.Errorf("traffic moved to %q before the new copies were ready", got)
		}
		return nil
	}
	secondDeploy(t, svc, app)
}

func TestBlueGreen_ACopyThatNeverGetsReadyLeavesTheOldVersionServingAndDiscardsTheIdleSlot(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.AppRolloutErr[testDeployNamespace+"/"+greenName(app)] = fmt.Errorf("%w: CrashLoopBackOff", k8s.ErrAppRollout)
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = 1
	kube.LogTail = "storefront-green: panic: cannot connect to the database"

	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if !strings.Contains(deploy.Spec.Report.LogTail, "cannot connect to the database") {
		t.Errorf("the report must say why the new copies failed: %q", deploy.Spec.Report.LogTail)
	}

	if deploy.Status != apphost.DeployStatusFailed || !strings.Contains(deploy.FailureReason, "CrashLoopBackOff") {
		t.Fatalf("status %q: %s", deploy.Status, deploy.FailureReason)
	}
	if got := kube.LiveSlotOf(testDeployNamespace, app.Name); got != k8s.SlotBlue {
		t.Errorf("live slot %q: the failed version must never serve", got)
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); exists {
		t.Error("the idle slot still holds the failed version")
	}
	if called(kube, "RollBackAppWorkload:") {
		t.Error("the generic rollback re-applies over the serving slot; a slot deploy must not use it")
	}
	rollback := deploy.Spec.Report.Rollback
	if rollback == nil || rollback.Outcome != apphost.RollbackPreviousKept {
		t.Errorf("rollback %+v, want previous-kept", rollback)
	}
	if deploy.Spec.Report.Strategy == nil || deploy.Spec.Report.Strategy.Phase != apphost.PhaseAborted {
		t.Errorf("strategy report %+v", deploy.Spec.Report.Strategy)
	}
	if status := deploys.appStatusOf(app.ID); status != apphost.StatusRunning {
		t.Errorf("the app is %q: the old version never stopped serving", status)
	}
}

func TestBlueGreen_AFlipThatFailsDiscardsTheIdleSlotToo(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("flip", errors.New("service update refused"))
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed || !strings.Contains(deploy.FailureReason, "service update refused") {
		t.Fatalf("status %q: %s", deploy.Status, deploy.FailureReason)
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); exists {
		t.Error("the idle slot survived a failed flip")
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("the live slot moved although the flip failed")
	}
}

func TestBlueGreen_AdoptionFailureFailsTheDeployBeforeAnythingRuns(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("adopt", errors.New("pods never became ready"))
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q", deploy.Status)
	}
	if called(kube, "Slot:apply") || called(kube, "Slot:flip") {
		t.Errorf("something ran after a failed adoption: %v", kube.Calls)
	}
}

func TestBlueGreen_ASecondFlipGoesBackToTheFirstSlot(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	third := deploys.getByID(secondDeploy(t, svc, app).ID)
	if third.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", third.Status, third.FailureReason)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("the third deploy must run in the slot the second left idle and flip to it")
	}
}

func TestBlueGreen_FlagOffDeploysRolling(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, false, nil)
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	for _, write := range []string{"Slot:adopt", "Slot:apply", "Slot:flip", "Slot:discard"} {
		if called(kube, write) {
			t.Errorf("%s ran with the flag off: %v", write, kube.Calls)
		}
	}
	if !called(kube, "ApplyAppWorkload:") {
		t.Error("the deploy did not roll")
	}
	if got := deploy.Spec.Report; got == nil || got.Strategy == nil || got.Strategy.Unavailable != apphost.UnavailableFlagOff || got.Strategy.Kind != apphost.StrategyRolling {
		t.Errorf("the report must say why it rolled: %+v", got)
	}
}

func TestBlueGreen_WhatRunsAsRollingAndWhy(t *testing.T) {
	cases := map[string]struct {
		change func(*apphost.App)
		reason string
	}{
		"no copies":      {func(a *apphost.App) { a.Replicas = 0 }, apphost.UnavailableStopped},
		"pre-deploy":     {func(a *apphost.App) { a.PreDeployCommand = []string{"migrate"} }, apphost.UnavailablePreDeploy},
		"the port moved": {func(a *apphost.App) { a.Port = 9090 }, apphost.UnavailableShapeDiffers},
		"an internal port": {func(a *apphost.App) {
			a.InternalPorts = []apphost.InternalPort{{Port: 5432, Protocol: apphost.ProtocolTCP}}
		}, apphost.UnavailableShapeDiffers},
		"the egress changed": {func(a *apphost.App) { a.Egress = apphost.EgressCloudflareTunnel }, apphost.UnavailableShapeDiffers},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app := blueGreenService(t, true, nil)
			changed := *app
			tc.change(&changed)
			svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID] = &changed
			deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
			if called(kube, "Slot:apply") {
				t.Fatalf("ran in a slot: %v", kube.Calls)
			}
			if deploy.Spec.Report == nil || deploy.Spec.Report.Strategy == nil || deploy.Spec.Report.Strategy.Unavailable != tc.reason {
				t.Fatalf("report %+v, want %q", deploy.Spec.Report, tc.reason)
			}
		})
	}
}

// The settings refuse a disk beside blue-green, but a disk may be added later: the deploy checks again.
func TestBlueGreen_AnAppWithADiskIsNotDeployedInTwoSlots(t *testing.T) {
	svc, deploys, _, app := blueGreenService(t, true, nil)
	previous, _ := svc.previousDeploy(&apphost.Deploy{ProjectID: app.ProjectID, AppID: app.ID, Revision: 99})
	if previous == nil {
		t.Fatal("no earlier deploy")
	}
	_ = deploys
	target := *app
	target.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	got := svc.whyNotBlueGreen(context.Background(), &apphost.Deploy{ProjectID: app.ProjectID, AppID: app.ID, Revision: 99},
		apphost.ConfigFromApp(app), &target, k8s.AppSlotState{Deploys: map[k8s.AppSlot]string{k8s.SlotBlue: "d"}})
	if got != apphost.UnavailableDisk {
		t.Fatalf("reason %q", got)
	}
}

// An app that has switched to green must keep deploying into the slot that serves, whatever it asks for now.
func TestBlueGreen_AppThatServesFromGreenNeverRollsIntoBlue(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green now serves
	changed := *app
	changed.DeployStrategy = apphost.StrategyRolling
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID] = &changed
	kube.Calls = nil

	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)

	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if called(kube, "ApplyAppWorkload:") {
		t.Errorf("a rolling apply into blue would leave green serving the old version: %v", kube.Calls)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("the new version must serve, from the idle slot")
	}
	until := kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen)
	if until.After(time.Now().Add(time.Second)) {
		t.Errorf("a rolling setting keeps no warm copies, but green is kept until %v", until)
	}
}

func TestBlueGreen_ABlueGreenAppWithTheFlagLaterOffStillDeploysIntoTheServingSlot(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green serves
	svc.SetFeatureFlags(features.NewStatic())
	kube.Calls = nil
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if called(kube, "ApplyAppWorkload:") {
		t.Errorf("rolled into the standby slot: %v", kube.Calls)
	}
	if deploy.Spec.Report.Strategy.Unavailable != apphost.UnavailableFlagOff {
		t.Errorf("report %+v", deploy.Spec.Report.Strategy)
	}
}

func TestBlueGreen_StandbyFollowsTheAppsSettingAndIsCappedByThePlatform(t *testing.T) {
	cases := []struct{ asked, want int }{{0, 15}, {10, 10}, {90, 60}}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.asked), func(t *testing.T) {
			svc, _, kube, app := blueGreenService(t, true, func(a *apphost.App) { a.StandbyMinutes = tc.asked })
			svc.SetStandbyLimits(15, 60)
			secondDeploy(t, svc, app)
			got := time.Until(kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue))
			if got < time.Duration(tc.want)*time.Minute-time.Minute || got > time.Duration(tc.want)*time.Minute+time.Second {
				t.Errorf("standby %v, want about %d minutes", got, tc.want)
			}
		})
	}
}

func TestBlueGreen_ARestartedPlatformFinishesAFlipThatAlreadyHappened(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SetLiveSlot(testDeployNamespace, app.Name, k8s.SlotGreen)
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := deploys.getByID(pending.ID).Status; got != apphost.DeployStatusSucceeded {
		t.Errorf("status %q: the new version already serves", got)
	}
}

func TestBlueGreen_ARestartedPlatformDiscardsASlotThatNeverFlipped(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := deploys.getByID(pending.ID)
	if got.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q", got.Status)
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); exists {
		t.Error("the unflipped slot was left running")
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("traffic moved without a flip")
	}
}

func TestBlueGreen_TheSweepStopsExpiredStandbysInEveryProjectNamespace(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	if got := svc.RetireExpiredStandbys(context.Background(), time.Now().Add(time.Hour)); got != 1 {
		t.Fatalf("retired %d, want 1", got)
	}
	if !kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the standby survived its time")
	}
	if got := svc.RetireExpiredStandbys(context.Background(), time.Now()); got != 0 {
		t.Errorf("retired %d with nothing expired", got)
	}
}

func TestBlueGreen_NothingRunningInTheClusterIsAFirstDeployWhateverTheHistorySays(t *testing.T) {
	svc, _, _, app := blueGreenService(t, true, nil)
	got := svc.whyNotBlueGreen(context.Background(), &apphost.Deploy{ProjectID: app.ProjectID, AppID: app.ID, Revision: 99},
		apphost.ConfigFromApp(app), app, k8s.AppSlotState{Live: k8s.SlotBlue, Deploys: map[k8s.AppSlot]string{}})
	if got != apphost.UnavailableNoLiveVersion {
		t.Fatalf("reason %q", got)
	}
}
