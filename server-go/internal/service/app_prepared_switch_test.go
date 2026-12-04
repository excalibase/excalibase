package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func deployWithFlag(t *testing.T, app *apphost.App, on bool) (*fakeDeployStore, *k8s.MockClient, *apphost.Deploy) {
	t.Helper()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	if on {
		svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	return deploys, kube, deploy
}

func TestPreparedSwitch_FlagOffPreparesNothing(t *testing.T) {
	_, kube, _ := deployWithFlag(t, sampleDiskApp(), false)
	if callIndex(kube.Calls, "PrepareAppSwitch:") >= 0 {
		t.Errorf("the flag is off: %v", kube.Calls)
	}
	for _, workload := range kube.AppWorkloads {
		if workload.PreparedSwitch {
			t.Error("the flag is off, the workload must not ask for a prepared switch")
		}
	}
}

func TestPreparedSwitch_ADiskAppIsPreparedBeforeItsWorkloadIsApplied(t *testing.T) {
	_, kube, _ := deployWithFlag(t, sampleDiskApp(), true)
	prepare, apply := callIndex(kube.Calls, "PrepareAppSwitch:"), callIndex(kube.Calls, "ApplyAppWorkload:")
	if prepare < 0 || apply < 0 || prepare > apply {
		t.Fatalf("the spare must run before anything is applied: %v", kube.Calls)
	}
	for _, workload := range kube.AppWorkloads {
		if !workload.PreparedSwitch {
			t.Error("a runtime that orders its own switch needs to be told it is prepared")
		}
	}
}

func TestPreparedSwitch_AnAppWithoutADiskIsNotPrepared(t *testing.T) {
	_, kube, _ := deployWithFlag(t, sampleDeployApp(), true)
	if callIndex(kube.Calls, "PrepareAppSwitch:") >= 0 {
		t.Errorf("a rolling update has nothing to prepare: %v", kube.Calls)
	}
}

func TestPreparedSwitch_AnImageThatCannotBePulledStopsTheDeployBeforeAnythingChanges(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
	kube.PrepareSwitchErr = fmt.Errorf("%w: pull access denied", k8s.ErrPrepareSwitch)
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := deploys.getByID(deploy.ID)
	if failed.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %s", failed.Status)
	}
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Errorf("the old copy must not be stopped for an image that cannot run: %v", kube.Calls)
	}
	if !errors.Is(kube.PrepareSwitchErr, k8s.ErrPrepareSwitch) {
		t.Fatal("setup")
	}
}

// The wait for the pull can take minutes: it belongs to the watch, not to the deploy request that holds the lease.
func TestPreparedSwitch_TheWaitForThePullIsNotInTheRequest(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
	var watch func()
	svc.async = func(f func()) { watch = f }
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if callIndex(kube.Calls, "PrepareAppSwitch:") >= 0 || deploys.getByID(deploy.ID).Status != apphost.DeployStatusPending {
		t.Fatalf("the request must return before the spare runs: %v, status %s", kube.Calls, deploys.getByID(deploy.ID).Status)
	}
	watch()
	prepare, apply := callIndex(kube.Calls, "PrepareAppSwitch:"), callIndex(kube.Calls, "ApplyAppWorkload:")
	if prepare < 0 || apply < prepare {
		t.Errorf("the watch prepares, then applies: %v", kube.Calls)
	}
}

func TestPreparedSwitch_APreDeployCommandStillPreparesBeforeTheSwitch(t *testing.T) {
	app := sampleDiskApp()
	app.PreDeployCommand = []string{"migrate"}
	svc, _, kube := newDiskDeployService(t, app, 20)
	svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	run, prepare, apply := callIndex(kube.Calls, "RunPreDeploy:"), callIndex(kube.Calls, "PrepareAppSwitch:"), callIndex(kube.Calls, "ApplyAppWorkload:")
	if run < 0 || prepare < run || apply < prepare {
		t.Errorf("command, then spare, then apply: %v", kube.Calls)
	}
}

// The spare can wait two minutes; while it does, a domain change or a new deploy must be able to take the lease.
func TestPreparedSwitch_TheLeaseIsFreeWhileTheSpareWaits(t *testing.T) {
	for name, command := range map[string][]string{"no pre-deploy command": nil, "with a pre-deploy command": {"migrate"}} {
		t.Run(name, func(t *testing.T) {
			app := sampleDiskApp()
			app.PreDeployCommand = command
			svc, _, kube := newDiskDeployService(t, app, 20)
			svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
			var held error
			kube.OnPrepare = func() {
				release, err := svc.holdApp(context.Background(), app.ProjectID, app.ID, OperationDeploy)
				if err == nil {
					release()
				}
				held = err
			}
			if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
				t.Fatal(err)
			}
			if callIndex(kube.Calls, "PrepareAppSwitch:") < 0 {
				t.Fatalf("the spare never ran: %v", kube.Calls)
			}
			if held != nil {
				t.Errorf("the app's lease was held while the spare waited: %v", held)
			}
		})
	}
}

// A restart while the spare waits must find the stage, or recovery would roll back a deploy that never switched.
func TestPreparedSwitch_TheReportSaysPrepareWhileTheSpareWaits(t *testing.T) {
	for name, command := range map[string][]string{"no pre-deploy command": nil, "with a pre-deploy command": {"migrate"}} {
		t.Run(name, func(t *testing.T) {
			app := sampleDiskApp()
			app.PreDeployCommand = command
			svc, deploys, kube := newDiskDeployService(t, app, 20)
			svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
			stageWhileWaiting := ""
			kube.OnPrepare = func() {
				if report := deploys.getByID(latestDeployID(t, deploys, app)).Spec.Report; report != nil {
					stageWhileWaiting = report.Stage
				}
			}
			if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
				t.Fatal(err)
			}
			if stageWhileWaiting != apphost.StagePrepare {
				t.Errorf("stage %q while the spare waited", stageWhileWaiting)
			}
		})
	}
}

// A crash while the switch is applied must not be settled as "nothing was switched".
func TestPreparedSwitch_TheReportLeavesPrepareBeforeTheWorkloadIsApplied(t *testing.T) {
	cases := map[string]struct {
		command []string
		stage   string
	}{
		"no pre-deploy command":     {nil, apphost.StageRollout},
		"with a pre-deploy command": {[]string{"migrate"}, apphost.StagePreDeploy},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			app := sampleDiskApp()
			app.PreDeployCommand = tc.command
			svc, deploys, kube := newDiskDeployService(t, app, 20)
			svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
			stageAtApply := ""
			kube.ApplyAppWorkloadFunc = func(context.Context, string, *k8s.AppWorkload) error {
				if report := deploys.getByID(latestDeployID(t, deploys, app)).Spec.Report; report != nil {
					stageAtApply = report.Stage
				}
				return nil
			}
			if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
				t.Fatal(err)
			}
			if stageAtApply != tc.stage {
				t.Errorf("stage %q while the workload was applied, want %q", stageAtApply, tc.stage)
			}
		})
	}
}

func TestStillPreparing_OnlyAPendingDeployInThePrepareStageCountsAsLost(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, _ := newDeployTestService(t, app)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StagePrepare})
	if !svc.stillPreparing(pending) {
		t.Error("a pending deploy in the prepare stage is the lost one")
	}
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout})
	if svc.stillPreparing(pending) {
		t.Error("another replica moved the deploy on: it must be left alone")
	}
}

// movedOnStore answers every read of the deploy as one another replica has already switched.
type movedOnStore struct {
	apphost.DeployStore
	movedID string
}

func (m movedOnStore) Get(projectID, appID, id string) (*apphost.Deploy, error) {
	deploy, err := m.DeployStore.Get(projectID, appID, id)
	if err != nil || deploy == nil || deploy.ID != m.movedID {
		return deploy, err
	}
	moved := *deploy
	moved.Status = apphost.DeployStatusRolling
	moved.Spec.Report = &apphost.DeployReport{Stage: apphost.StageRollout}
	return &moved, nil
}

func TestResume_ADeployAnotherReplicaSwitchedMeanwhileIsNotFailedAsLost(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePrepare})
	svc.deploys = movedOnStore{DeployStore: deploys, movedID: deploy.ID}
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A deploy wrongly settled fails within a few milliseconds; give it the same window to do so.
	for until := time.Now().Add(300 * time.Millisecond); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		if deploys.getByID(deploy.ID).Status == apphost.DeployStatusFailed {
			t.Fatal("a deploy another replica had switched was failed as lost")
		}
	}
	if len(kube.RollBacks) != 0 {
		t.Errorf("rolled back: %v", kube.RollBacks)
	}
}

func TestPreparedSwitch_TheFlagAlsoSpeedsUpTheDiskAppsProbes(t *testing.T) {
	_, kube, _ := deployWithFlag(t, sampleDiskApp(), true)
	for _, workload := range kube.AppWorkloads {
		if workload.Deployment.Spec.Template.Spec.Containers[0].StartupProbe == nil {
			t.Error("the flag is on: the disk app needs the startup probe")
		}
	}
}

func TestPreparedSwitch_FlagOffKeepsTheStockProbes(t *testing.T) {
	_, kube, _ := deployWithFlag(t, sampleDiskApp(), false)
	for _, workload := range kube.AppWorkloads {
		if workload.Deployment.Spec.Template.Spec.Containers[0].StartupProbe != nil {
			t.Error("the flag is off")
		}
	}
}

func failedPreparedDiskDeploy(t *testing.T) (*fakeDeployStore, *k8s.MockClient, *apphost.Deploy) {
	t.Helper()
	return failedDiskDeploy(t, true)
}

// failedDiskDeploy fails the rollout of a deploy of a disk app and waits until the deploy is settled and restored.
func failedDiskDeploy(t *testing.T, flagOn bool) (*fakeDeployStore, *k8s.MockClient, *apphost.Deploy) {
	t.Helper()
	app := sampleDeployApp()
	app.ID = "app-deploy1"
	app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetDiskLimits(fixedDiskLimit{maxBytes: 3 << 30})
	if flagOn {
		svc.SetFeatureFlags(features.NewStatic(features.AppDiskPreparedSwitch))
	}
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = 1
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 1 || kube.RollBacks[0] == nil {
		t.Fatalf("the previous deploy must be put back once: %v", kube.RollBacks)
	}
	return deploys, kube, failed
}

func TestPreparedSwitch_AFailedDiskDeployIsStillRestored(t *testing.T) {
	deploys, _, failed := failedPreparedDiskDeploy(t)
	outcome := reportOf(t, deploys, failed.ID).Rollback.Outcome
	if outcome != apphost.RollbackRestored {
		t.Errorf("outcome %q", outcome)
	}
}

func TestPreparedSwitch_TheRestoredCopyIsProbedAsFastAsTheDeployWas(t *testing.T) {
	_, kube, _ := failedPreparedDiskDeploy(t)
	if kube.RollBacks[0].Deployment.Spec.Template.Spec.Containers[0].StartupProbe == nil {
		t.Error("putting the old copy back is a switch like any other: it needs the fast probes too")
	}
}

func TestPreparedSwitch_FlagOffRestoresWithTheStockProbes(t *testing.T) {
	_, kube, _ := failedDiskDeploy(t, false)
	if kube.RollBacks[0].Deployment.Spec.Template.Spec.Containers[0].StartupProbe != nil {
		t.Error("the flag is off: the restore keeps the stock probes")
	}
}

func TestPreparedSwitch_TheRestoreDoesNotPrepareAgain(t *testing.T) {
	_, kube, _ := failedPreparedDiskDeploy(t)
	prepares := countCalls(kube, "PrepareAppSwitch:")
	if prepares != 1 {
		t.Errorf("the image is already on the node: %d prepares", prepares)
	}
}

func TestPreparedSwitch_TheRestoreStopsTheFailedCopyBeforeItStartsTheOldOne(t *testing.T) {
	_, kube, _ := failedPreparedDiskDeploy(t)
	strategy := kube.RollBacks[0].Deployment.Spec.Strategy.Type
	if strategy != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("strategy %q: a restore that could surge would run two writers on the disk", strategy)
	}
}
