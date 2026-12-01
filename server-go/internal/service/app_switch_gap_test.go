package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func TestGapMeter_CountsTheTimeNothingServed(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start, true)
	meter.observe(start.Add(100*time.Millisecond), 0)
	meter.observe(start.Add(2*time.Second), 0)
	meter.observe(start.Add(3*time.Second), 1)
	if got := meter.gap(); got != 2900*time.Millisecond {
		t.Errorf("gap %s: it runs from the first sample with nothing ready to the first ready copy", got)
	}
}

func TestGapMeter_AnAppThatNeverStoppedServingHasNoGap(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start, true)
	meter.observe(start.Add(time.Second), 1)
	meter.observe(start.Add(2*time.Second), 1)
	if got := meter.gap(); got != 0 {
		t.Errorf("gap %s", got)
	}
}

func TestGapMeter_AppThatServedNothingBeforeHasNoGap(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start, false)
	meter.observe(start.Add(time.Second), 0)
	meter.observe(start.Add(5*time.Second), 1)
	if got := meter.gap(); got != 0 {
		t.Errorf("gap %s: a first deploy has nothing to be down", got)
	}
}

func TestGapMeter_StillDownIsNotAGap(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start, true)
	meter.observe(start.Add(time.Second), 0)
	if got := meter.gap(); got != 0 {
		t.Errorf("gap %s: a copy that never came back has no finished switch", got)
	}
}

func runDiskDeploy(t *testing.T, app *apphost.App, servingBefore int32, downFor time.Duration) *apphost.DeployReport {
	t.Helper()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.gapPoll = time.Millisecond
	key := testDeployNamespace + "/" + k8s.AppObjectName(app.Name)
	kube.AppAvailable[key] = servingBefore
	kube.AppRolloutFunc = func(ctx context.Context, _, _, _ string, _ time.Duration) error {
		kube.SetAppAvailable(key, 0)
		time.Sleep(downFor)
		kube.SetAppAvailable(key, 1)
		time.Sleep(10 * time.Millisecond)
		return nil
	}
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	return deploys.getByID(returned.ID).Spec.Report
}

func TestDiskDeploy_ReportsHowLongNothingServed(t *testing.T) {
	report := runDiskDeploy(t, sampleDiskApp(), 1, 80*time.Millisecond)
	if report == nil || report.Switch == nil {
		t.Fatalf("a disk app's deploy reports its switch: %+v", report)
	}
	if got := report.Switch.GapMillis; got < 60 || got > 1500 {
		t.Errorf("gap %d ms, the copy was down for about 80", got)
	}
}

func TestDeployWithoutADisk_HasNoSwitchReport(t *testing.T) {
	report := runDiskDeploy(t, sampleDeployApp(), 1, 20*time.Millisecond)
	if report != nil && report.Switch != nil {
		t.Errorf("only a disk app stops its old copy: %+v", report.Switch)
	}
}

func TestDiskDeploy_FirstDeployReportsNoGap(t *testing.T) {
	report := runDiskDeploy(t, sampleDiskApp(), 0, 20*time.Millisecond)
	if report != nil && report.Switch != nil {
		t.Errorf("nothing served before, so there was no gap: %+v", report.Switch)
	}
}

func TestDiskDeploy_AFailedApplyDoesNotLeaveAMeterBehind(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	kube.ApplyAppWorkloadFunc = func(context.Context, string, *k8s.AppWorkload) error { return errors.New("api server down") }
	kube.AppAvailable[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)] = 1
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	svc.gapMu.Lock()
	defer svc.gapMu.Unlock()
	if len(svc.gapMeters) != 0 {
		t.Errorf("a deploy that never applied keeps no meter: %d left", len(svc.gapMeters))
	}
}
