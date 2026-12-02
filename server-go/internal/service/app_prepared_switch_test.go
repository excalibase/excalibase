package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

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
