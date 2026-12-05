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
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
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

func withPreDeploy(a *apphost.App) { a.PreDeployCommand = []string{"migrate"} }

func TestBlueGreen_APreDeployCommandRunsBeforeTheNewVersionStartsBesideTheOld(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, withPreDeploy)
	ranBeforeApply := false
	kube.PreDeployRuns = nil
	kube.PreDeployFunc = func(context.Context, string, *k8s.AppWorkload, time.Duration) (k8s.PreDeployResult, error) {
		_, started := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen)
		ranBeforeApply = !started
		return k8s.PreDeployResult{}, nil
	}
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if !ranBeforeApply || len(kube.PreDeployRuns) != 1 {
		t.Fatalf("the migration must run once, before the new copies exist (ran first %v, runs %d)", ranBeforeApply, len(kube.PreDeployRuns))
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Error("the deploy did not switch")
	}
}

func TestBlueGreen_AFailedPreDeployCommandSwitchesNothing(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, withPreDeploy)
	kube.PreDeployResult = k8s.PreDeployResult{ExitCode: 3, Failure: "exit 3"}
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q", deploy.Status)
	}
	if called(kube, "Slot:apply") || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Errorf("something started after a failed migration: %v", kube.Calls)
	}
}

// Once an app serves from green, every deploy that cannot be blue-green still has to run its checks.
func TestBlueGreen_AnAppOnGreenStillRunsItsPreDeployCommand(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green serves
	changed := *app
	changed.DeployStrategy, changed.PreDeployCommand = apphost.StrategyRolling, []string{"migrate"}
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID] = &changed
	kube.PreDeployRuns = nil
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if len(kube.PreDeployRuns) != 1 {
		t.Fatalf("pre-deploy ran %d times: the migration was skipped", len(kube.PreDeployRuns))
	}
}

func TestBlueGreen_AnAppOnGreenCanBeStoppedByAZeroReplicaDeploy(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green serves
	changed := *app
	changed.Replicas, changed.DeployStrategy = 0, apphost.StrategyRolling
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID] = &changed
	kube.Calls = nil
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if !slices.Contains(kube.Calls, "ApplyAppWorkload:"+testDeployNamespace+"/"+greenName(app)) {
		t.Errorf("the slot that serves was not scaled to zero: %v", kube.Calls)
	}
	if called(kube, "Slot:flip") {
		t.Error("a slot with no copies cannot take traffic")
	}
	if got := deploys.appStatusOf(app.ID); got != apphost.StatusStopped {
		t.Errorf("the app is %q, want stopped", got)
	}
}

func TestBlueGreen_AnAppOnGreenThatGotADiskSaysHowToMoveBack(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	target := *app
	target.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	_ = kube
	_, err := svc.planStrategy(context.Background(), &apphost.Deploy{ProjectID: app.ProjectID, AppID: app.ID, Revision: 99},
		apphost.ConfigFromApp(&target), &target, testDeployNamespace)
	if err == nil || !strings.Contains(err.Error(), "second slot") {
		t.Fatalf("err %v: a disk app that serves from green must say what to do", err)
	}
}

func TestBlueGreen_AFlipThatMovedTrafficButCouldNotWriteTheStopTimeStillSucceeds(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("flip-after-move", errors.New("deployment update refused"))
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s: the new version serves, so the deploy succeeded", deploy.Status, deploy.FailureReason)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Fatal("traffic did not move")
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the old copies were left with no time to stop")
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !exists {
		t.Error("the serving slot was discarded")
	}
	if got := deploy.Spec.Report.Strategy.Phase; got != apphost.PhaseStandby {
		t.Errorf("phase %q", got)
	}
}

func TestBlueGreen_TheSweepGivesAStandbyThatNeverGotATimeOneAndDoesNotStopItAtOnce(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	kube.UnmarkStandby(testDeployNamespace, app.Name, k8s.SlotBlue) // as if the time was never written
	now := time.Now()
	if got := svc.RetireExpiredStandbys(context.Background(), now); got != 0 {
		t.Fatalf("the sweep stopped %d slots at once; it must only stamp them", got)
	}
	until := kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue)
	if until.Before(now.Add(14*time.Minute)) || until.After(now.Add(16*time.Minute)) {
		t.Errorf("stamped until %v, want about the default standby", until)
	}
	if got := svc.RetireExpiredStandbys(context.Background(), now.Add(time.Hour)); got != 1 {
		t.Errorf("retired %d once the stamped time passed", got)
	}
}

func TestBlueGreen_ThePreparedSlotCarriesAStopTimeFromTheMomentItIsApplied(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	var during time.Time
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		during = kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotGreen)
		return nil
	}
	secondDeploy(t, svc, app)
	if during.IsZero() || during.Before(time.Now().Add(svc.timeout)) {
		t.Errorf("the slot being prepared has stop time %v: a crashed platform would leave it running for ever", during)
	}
}

func TestBlueGreen_ARestartAfterTheFlipStampsTheOldSlotToo(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SetLiveSlot(testDeployNamespace, app.Name, k8s.SlotGreen)
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the old copies would run for ever: the platform restarted before it wrote their stop time")
	}
}

func TestBlueGreen_ARestartDiscardsOnlyACopyThatIsThisDeploys(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, "an-earlier-deploys-warm-copy")
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !exists {
		t.Error("the restart discarded a slot that another deploy owns")
	}
	if deploys.getByID(pending.ID).Status != apphost.DeployStatusFailed {
		t.Error("the unfinished deploy was left running")
	}
}

func TestBlueGreen_TheSweepRunsEvenWhenResumingRolloutsFails(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	deploys.listErr = errors.New("store down")
	svc.sweepIfLeader(context.Background(), leaderLeadership{})
	if !called(kube, "Slot:retire") {
		t.Errorf("the standby sweep was skipped because listing rollouts failed: %v", kube.Calls)
	}
}

func TestBlueGreen_WithTheFlagOffTheSweepRunsOnlyEveryTenthTick(t *testing.T) {
	svc, _, kube, _ := blueGreenService(t, false, nil)
	kube.Calls = nil
	for range 9 {
		svc.sweepIfLeader(context.Background(), leaderLeadership{})
	}
	if called(kube, "Slot:retire") {
		t.Fatal("the sweep listed every namespace on each of the first nine ticks with the flag off")
	}
	svc.sweepIfLeader(context.Background(), leaderLeadership{})
	if !called(kube, "Slot:retire") {
		t.Error("with the flag off, copies a switch left warm are never stopped")
	}
}

func TestBlueGreen_ANewDeployDuringStandbyMarksTheEarlierDeploysReportRetired(t *testing.T) {
	svc, deploys, _, app := blueGreenService(t, true, nil)
	second := secondDeploy(t, svc, app)
	third := deploys.getByID(secondDeploy(t, svc, app).ID)
	if third.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", third.Status, third.FailureReason)
	}
	earlier := deploys.getByID(second.ID).Spec.Report.Strategy
	if earlier.Phase != apphost.PhaseRetired {
		t.Errorf("the second deploy's report still says %q: its warm slot was overwritten", earlier.Phase)
	}
}

func TestRolloutNeed_ABlueGreenDeployNeedsAWholeSecondSetOfCopies(t *testing.T) {
	live := k8s.AppPods{Count: 3, CPUMilli: 300, MemBytes: 300, MaxCPUMilli: 100, MaxMemBytes: 100}
	rollingCPU, _, _, _ := rolloutNeed(live, 3, 1, 100, 100)
	slotCPU, _, _, _ := rolloutNeed(live, 3, 3, 100, 100)
	if rollingCPU != 100 || slotCPU != 300 {
		t.Fatalf("rolling needs %d, blue-green %d: want one extra copy against three", rollingCPU, slotCPU)
	}
}

func TestBlueGreen_TheNamespaceQuotaHoldsASecondSetOfCopiesOnlyWhileTheFlagIsOn(t *testing.T) {
	_, _, kubeOn, _ := blueGreenService(t, true, nil)
	_, _, kubeOff, _ := blueGreenService(t, false, nil)
	on, off := kubeOn.NamespaceQuotas[testDeployNamespace].Pods, kubeOff.NamespaceQuotas[testDeployNamespace].Pods
	if on <= off {
		t.Fatalf("quota with the flag on %d pods, off %d: two slots need more", on, off)
	}
}

// A rolling update runs one pod over; a switch runs the whole second set beside the first.
func TestAdmitSlots_ASwitchNeedsRoomForAWholeSecondSetOfCopies(t *testing.T) {
	app := sampleDeployApp()
	svc, _, kube := newDeployTestService(t, app)
	kube.Placement = k8s.RuntimePlacement{OverheadCPUMilli: 10, OverheadMemBytes: 32 * mi}
	kube.Capacity = oneNodeCluster(1000, 1000*mi, 900, 100*mi) // 100m free: one more pod of 60m, not three
	kube.LivePods = map[string]k8s.AppPods{testDeployNamespace + "/" + app.ID: {Count: 3, CPUMilli: 180, MemBytes: 480 * mi, MaxCPUMilli: 60, MaxMemBytes: 160 * mi}}
	tier, err := config.GetAppTierConfig(domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	deploy := &apphost.Deploy{AppID: app.ID}
	if err := svc.admitSlots(context.Background(), testDeployNamespace, deploy, tier, 3, false); err != nil {
		t.Fatalf("a rolling update of three copies needs one more pod: %v", err)
	}
	if err := svc.admitSlots(context.Background(), testDeployNamespace, deploy, tier, 3, true); !errors.Is(err, ErrAppCapacity) {
		t.Fatalf("err %v: a switch needs three more pods and the cluster has room for one", err)
	}
}

// A deploy another deploy has replaced must not be settled by a restart.
type everFinishedStore struct{ apphost.DeployStore }

func (s everFinishedStore) Get(projectID, appID, id string) (*apphost.Deploy, error) {
	deploy, err := s.DeployStore.Get(projectID, appID, id)
	if deploy != nil {
		moved := *deploy
		moved.Status = apphost.DeployStatusSucceeded
		return &moved, err
	}
	return deploy, err
}

func TestBlueGreen_ARestartLeavesADeployThatWasReplacedMeanwhileAlone(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	svc.deploys = everFinishedStore{DeployStore: deploys}
	svc.settleSlotDeploy(context.Background(), deploys.getByID(pending.ID), svc.runtime.(SlotRuntime), app, testDeployNamespace)
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !exists {
		t.Error("a deploy that was no longer current had its copies discarded")
	}
}

func TestBlueGreen_ADeployThatNeedsASecondSetOfCopiesIsRefusedWhereARollingOneFits(t *testing.T) {
	standard := func(a *apphost.App) { a.Tier, a.Replicas = domain.Standard, 3 }
	tier, err := config.GetAppTierConfig(domain.Standard)
	if err != nil {
		t.Fatal(err)
	}
	podCPU, podMem, err := requestFootprint(tier.CPURequest, tier.MemoryRequest, k8s.RuntimePlacement{})
	if err != nil {
		t.Fatal(err)
	}
	for _, flagOn := range []bool{false, true} {
		svc, deploys, kube, app := blueGreenService(t, flagOn, standard)
		kube.LivePods = map[string]k8s.AppPods{testDeployNamespace + "/" + app.ID: {Count: 3, CPUMilli: 3 * podCPU, MemBytes: 3 * podMem, MaxCPUMilli: podCPU, MaxMemBytes: podMem}}
		// Room for one more pod and a half, not for three.
		kube.Capacity = oneNodeCluster(100000, 1000<<30, 100000-podCPU-podCPU/2, 0)
		deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
		refused := deploy.Status == apphost.DeployStatusFailed && strings.Contains(deploy.FailureReason, "no room")
		if refused != flagOn {
			t.Errorf("flag %v: status %q (%s), refused %v", flagOn, deploy.Status, deploy.FailureReason, refused)
		}
	}
}

func TestBlueGreen_ARouteThatFailsOnceAfterTheServiceMovedIsWrittenAgainAndTheDeploySucceeds(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("flip-route-once", errors.New("ingress refused"))
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	flips := 0
	for _, call := range kube.Calls {
		if call == "Slot:flip" {
			flips++
		}
	}
	if flips != 2 {
		t.Errorf("the route was written %d times, want the flip and one retry", flips-1)
	}
}

func TestBlueGreen_ARouteThatStaysBrokenAfterTheServiceMovedFailsTheDeployLoudlyAndKeepsTheServingSlot(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("flip-route", errors.New("ingress refused"))
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q: the route is still the old version's, which is not a success", deploy.Status)
	}
	if !strings.Contains(deploy.FailureReason, "route") {
		t.Errorf("reason %q does not say the route is stale", deploy.FailureReason)
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); !exists || called(kube, "Slot:discard") {
		t.Error("the slot that serves was discarded")
	}
	if kube.StandbyUntil(testDeployNamespace, app.Name, k8s.SlotBlue).IsZero() {
		t.Error("the old copies have no stop time")
	}
	if got := deploy.Spec.Report; got == nil || got.Rollback != nil && got.Rollback.Outcome == apphost.RollbackPreviousKept {
		t.Errorf("the report says the previous version kept serving: %+v", got)
	}
}

func TestBlueGreen_ARollingDeployOnGreenKeepsNoWarmCopiesAndStopsTheOldSlotAtOnce(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green serves, blue is warm
	changed := *app
	changed.DeployStrategy = apphost.StrategyRolling
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID] = &changed
	kube.Calls = nil
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Fatal("setup: the deploy did not move back to the first slot")
	}
	if !kube.SlotStopped(testDeployNamespace, app.Name, k8s.SlotGreen) {
		t.Error("the old slot keeps running until the sweep: nothing asked for a standby")
	}
}

func TestBlueGreen_ABlueGreenDeployStillKeepsItsOldCopiesWarm(t *testing.T) {
	svc, _, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app)
	if kube.SlotStopped(testDeployNamespace, app.Name, k8s.SlotBlue) {
		t.Error("the standby was cut short")
	}
}

func TestBlueGreen_ARestartMidwayThroughAStopOfAnAppOnGreenWaitsOnGreen(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green serves
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, "d-green")
	stopped := *app
	stopped.Replicas = 0
	pending := seedUnfinishedDeploy(t, deploys, &stopped, apphost.DeployStatusRolling)
	waited := make(chan string, 4)
	kube.AppRolloutFunc = func(_ context.Context, _, name, _ string, _ time.Duration) error {
		waited <- name
		return nil
	}
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-waited:
		if name != greenName(app) {
			t.Errorf("the restart waited on %s: the serving slot is %s", name, greenName(app))
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the unfinished stop %s was never watched", pending.ID)
	}
}

func TestBlueGreen_ARetryThatFailsEarlierAfterTheRouteFailureIsStillAStaleRouteNotASuccess(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("flip-route-once", errors.New("ingress refused"))
	kube.SetSlotError("flip-then", errors.New("policy refused"))
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed || !strings.Contains(deploy.FailureReason, "route") {
		t.Fatalf("%q %q: traffic moved and the route is stale", deploy.Status, deploy.FailureReason)
	}
	if called(kube, "Slot:discard") {
		t.Error("the slot that serves was discarded")
	}
}
