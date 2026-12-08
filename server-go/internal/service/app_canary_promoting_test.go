package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// acceptedPromote promotes a running canary and stops before the background part, which the returned func runs.
func acceptedPromote(t *testing.T) (svc *AppDeployService, deploys *fakeDeployStore, kube *k8s.MockClient, app *apphost.App, deploy *apphost.Deploy, finish func()) {
	t.Helper()
	svc, deploys, kube, app = canaryService(t, func(a *apphost.App) { a.Status = apphost.StatusRunning })
	deploy = runningCanary(t, svc, deploys, kube, app)
	svc.async = func(f func()) { finish = f }
	answered, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app))
	if err != nil {
		t.Fatal(err)
	}
	if !promoting(answered) || finish == nil {
		t.Fatalf("answered %q %+v, want a canary being promoted", answered.Status, answered.Spec.Report.Strategy)
	}
	svc.async = func(f func()) { f() }
	return svc, deploys, kube, app, deploy, finish
}

// duringWait runs f while the promote waits for its copies.
func duringWait(kube *k8s.MockClient, f func()) {
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		f()
		return nil
	}
}

func TestPromoting_FinishesOnItsOwn(t *testing.T) {
	_, deploys, kube, app, deploy, finish := acceptedPromote(t)
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Fatal("traffic moved inside the request")
	}
	finish()
	got := deploys.getByID(deploy.ID)
	if got.Status != apphost.DeployStatusSucceeded || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Fatalf("status %q live %q", got.Status, kube.LiveSlotOf(testDeployNamespace, app.Name))
	}
	if strategy := got.Spec.Report.Strategy; strategy.Phase != apphost.PhaseStandby || strategy.PromoteAt != nil {
		t.Errorf("report %+v", strategy)
	}
}

func TestPromoting_NoLeaseIsHeldWhileTheCopiesComeUp(t *testing.T) {
	svc, _, kube, app, _, finish := acceptedPromote(t)
	free := false
	duringWait(kube, func() {
		if release, err := svc.holdApp(context.Background(), app.ProjectID, app.ID, OperationDeploy); err == nil {
			free = true
			release()
		}
	})
	finish()
	if !free {
		t.Error("the wait held the app's lease: an abort, a pause and the sweep would all queue behind it")
	}
}

func TestPromoting_AnAbortOrAPauseWins(t *testing.T) {
	for name, stop := range map[string]func(*AppDeployService, *apphost.App, string) error{
		"abort": func(svc *AppDeployService, app *apphost.App, id string) error {
			_, err := svc.AbortCanary(context.Background(), app.ProjectID, app.ID, id)
			return err
		},
		"pause": func(svc *AppDeployService, app *apphost.App, _ string) error {
			_, err := svc.PauseApp(context.Background(), app.ProjectID, app.ID)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, deploy, finish := acceptedPromote(t)
			duringWait(kube, func() {
				if err := stop(svc, app, deploy.ID); err != nil {
					t.Errorf("%s during the wait: %v", name, err)
				}
			})
			finish()
			if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusAborted || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
				t.Errorf("status %q live %q: the promote went on", got, kube.LiveSlotOf(testDeployNamespace, app.Name))
			}
		})
	}
}

func TestPromoting_ARestartIsPickedUpByTheSweep(t *testing.T) {
	svc, deploys, kube, app, deploy, _ := acceptedPromote(t)
	svc.promotes.Clear() // the process that accepted it is gone
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusSucceeded || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Errorf("status %q live %q", got, kube.LiveSlotOf(testDeployNamespace, app.Name))
	}
	if !called(kube, "Slot:canary-scale") {
		t.Error("a promote that was lost before it scaled the canary was switched at its small count")
	}
}

func TestPromoting_TheSweepLeavesOneRunningHereAlone(t *testing.T) {
	svc, deploys, _, _, deploy, _ := acceptedPromote(t)
	svc.SweepCanaries(context.Background(), time.Now().Add(time.Hour))
	if got := deploys.getByID(deploy.ID); !promoting(got) {
		t.Errorf("status %q: past its hold a promote under way is neither ended nor started twice", got.Status)
	}
}

func TestPromoting_AnUnhealthyCanaryIsStillEnded(t *testing.T) {
	svc, deploys, kube, app, deploy, _ := acceptedPromote(t)
	kube.SetCanaryProblem(testDeployNamespace, app.Name, "CrashLoopBackOff")
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusAborted {
		t.Errorf("status %q", got)
	}
}

func TestPromoting_WhatChangedMeanwhileEndsThePromote(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *AppDeployService, *apphost.App){
		"the app was edited": func(t *testing.T, svc *AppDeployService, app *apphost.App) {
			current, err := svc.lookupApp(app.ProjectID, app.ID)
			if err == nil {
				err = svc.apps.Update(current, current.Version)
			}
			if err != nil {
				t.Error(err)
			}
		},
		"the flag went off": func(_ *testing.T, svc *AppDeployService, _ *apphost.App) {
			svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen))
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, deploys, kube, app, deploy, finish := acceptedPromote(t)
			duringWait(kube, func() { change(t, svc, app) })
			finish()
			got := deploys.getByID(deploy.ID)
			if got.Status != apphost.DeployStatusCanary || promoting(got) || got.Spec.Report.Strategy.PromoteError == "" {
				t.Errorf("status %q report %+v", got.Status, got.Spec.Report.Strategy)
			}
			if canary := kube.CanaryOf(testDeployNamespace, app.Name); canary == nil || canary.Copies != 1 {
				t.Errorf("canary %+v, want it back at one copy", canary)
			}
		})
	}
}

func TestPromoting_AskingAgainStartsNoSecondOne(t *testing.T) {
	svc, deploys, _, app, deploy, _ := acceptedPromote(t)
	before := deploys.getByID(deploy.ID).Spec.Report.Strategy.PromoteAt
	svc.async = func(func()) { t.Error("a second promote was started") }
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	if after := deploys.getByID(deploy.ID).Spec.Report.Strategy.PromoteAt; !after.Equal(*before) {
		t.Error("asking again began the promote anew")
	}
}

// A promote that ended and was asked for again must not be finished by the first one's wait.
func TestPromoting_AnEarlierPromotesWaitDoesNotFinishALaterOne(t *testing.T) {
	_, deploys, kube, app, deploy, finish := acceptedPromote(t)
	duringWait(kube, func() {
		got := deploys.getByID(deploy.ID)
		strategy := strategyOf(got)
		later := strategy.PromoteAt.Add(time.Second)
		strategy.PromoteAt = &later
		_ = deploys.UpdateReport(deploy.ID, reportWithStrategy(got, strategy))
	})
	finish()
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("an earlier promote's wait switched traffic for a later one")
	}
}

func TestPromoting_APromoteThatCannotBeRecordedStartsNothing(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	deploys.mu.Lock()
	deploys.reportErr = errors.New("db down")
	deploys.mu.Unlock()
	kube.Calls = nil
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err == nil {
		t.Fatal("a promote that a restart would lose was accepted")
	}
	if called(kube, "Slot:canary-scale") {
		t.Error("the canary was scaled")
	}
}

func TestPromoteFailure_ShowsNoInternals(t *testing.T) {
	if got := promoteFailure(fmt.Errorf("dial tcp 10.0.0.1: %w", errors.New("secret-host"))); got == "" || got == "secret-host" {
		t.Error(got)
	}
}

// The cluster could not be read once the copies were up: the promote is neither ended nor forgotten.
func TestPromoting_AClusterThatCannotBeReadForAMomentLeavesItToTheNextSweep(t *testing.T) {
	svc, deploys, kube, app, deploy, finish := acceptedPromote(t)
	duringWait(kube, func() { kube.SetSlotError("state", errors.New("api server away")) })
	finish()
	if got := deploys.getByID(deploy.ID); !promoting(got) {
		t.Fatalf("status %q report %+v, want it still promoting", got.Status, got.Spec.Report.Strategy)
	}
	kube.AppRolloutFunc = nil
	kube.SetSlotError("state", nil)
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusSucceeded || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Errorf("status %q live %q", got, kube.LiveSlotOf(testDeployNamespace, app.Name))
	}
}

func TestPromoting_AClusterThatStaysUnreadableEndsItOnceItsTimeIsUp(t *testing.T) {
	svc, deploys, kube, _, deploy, _ := acceptedPromote(t)
	got := deploys.getByID(deploy.ID)
	strategy := strategyOf(got)
	long := time.Now().Add(-24 * time.Hour)
	strategy.PromoteAt = &long
	if err := deploys.UpdateReport(deploy.ID, reportWithStrategy(got, strategy)); err != nil {
		t.Fatal(err)
	}
	svc.promotes.Clear()
	kube.SetSlotError("state", errors.New("api server away"))
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID); promoting(got) || got.Spec.Report.Strategy.PromoteError == "" {
		t.Errorf("report %+v, want the promote ended", got.Spec.Report.Strategy)
	}
}

// A renamed app runs under its old name until its next deploy, and after the switch no canary is left to find it by.
func TestPromoting_ARenamedAppWhosePromoteWasNotRecordedIsRecordedByTheSweep(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	deploy := runningCanary(t, svc, deploys, kube, app)
	renameApp(t, svc, app, "renamed")
	deploys.mu.Lock()
	deploys.finishCanaryErr = errors.New("db down")
	deploys.mu.Unlock()
	if _, err := svc.PromoteCanary(context.Background(), app.ProjectID, app.ID, deploy.ID, appVersionOf(t, svc, app)); err != nil {
		t.Fatal(err)
	}
	deploys.mu.Lock()
	deploys.finishCanaryErr = nil
	deploys.mu.Unlock()
	svc.SweepCanaries(context.Background(), time.Now())
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusSucceeded || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Errorf("status %q live %q", got, kube.LiveSlotOf(testDeployNamespace, app.Name))
	}
}

// A single host makes the promote's copies itself, from the workload it is given.
func TestPromoting_TheCanarysVersionKeepsItsPullCredential(t *testing.T) {
	svc, deploys, kube, app := canaryService(t, nil)
	registries, _, _ := newRegistryService(t)
	if _, err := registries.Set(app.ProjectID, "ghcr.io", testRegistryCredential); err != nil {
		t.Fatal(err)
	}
	svc.SetRegistryCredentials(registries)
	deploy := runningCanary(t, svc, deploys, kube, app)
	run, err := svc.liveCanaryRun(context.Background(), app, deploy)
	if err != nil {
		t.Fatal(err)
	}
	if run.workload.PullSecret == nil {
		t.Error("a private image is rendered without its credential")
	}
}

type scaleSpy struct {
	*k8s.MockClient
	scales []k8s.CanaryScale
}

func (s *scaleSpy) ScaleCanary(ctx context.Context, namespace, appName, appID string, scale k8s.CanaryScale) error {
	s.scales = append(s.scales, scale)
	return s.MockClient.ScaleCanary(ctx, namespace, appName, appID, scale)
}

// With nothing rendered a single host can only remove copies, so it never waits for new ones again.
func TestPromoting_OneThatEndsOnlyTakesCopiesAway(t *testing.T) {
	svc, _, kube, _, _, finish := acceptedPromote(t)
	spy := &scaleSpy{MockClient: kube}
	svc.runtime = spy
	kube.SetSlotError("flip", errors.New("refused"))
	finish()
	if len(spy.scales) != 2 || spy.scales[0].Workload == nil || spy.scales[1].Workload != nil {
		t.Errorf("scales %+v, want up with the version and back without", spy.scales)
	}
}
