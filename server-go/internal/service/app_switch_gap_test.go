package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func TestGapMeter_CountsTheTimeNothingServed(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start)
	meter.observe(start.Add(100*time.Millisecond), 0)
	meter.observe(start.Add(2*time.Second), 0)
	meter.observe(start.Add(3*time.Second), 1)
	if got := meter.gap(); got != 2900*time.Millisecond {
		t.Errorf("gap %s: it runs from the first sample with nothing ready to the first ready copy", got)
	}
}

func TestGapMeter_AnAppThatNeverStoppedServingHasNoGap(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start)
	meter.observe(start.Add(time.Second), 1)
	meter.observe(start.Add(2*time.Second), 1)
	if got := meter.gap(); got != 0 {
		t.Errorf("gap %s", got)
	}
}

func TestGapMeter_StillDownIsNotAGap(t *testing.T) {
	start := time.Unix(1000, 0)
	meter := newGapMeter(start)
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

func TestDiskDeploy_FirstDeployLeavesNoMeterOrSampler(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, _ := newDiskDeployService(t, app, 20)
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	svc.gapMu.Lock()
	defer svc.gapMu.Unlock()
	if len(svc.gapMeters) != 0 {
		t.Errorf("an app that served nothing has no gap to meter: %d left", len(svc.gapMeters))
	}
}

// slowApply is a runtime whose apply takes a while with the old copy already down, as on a single host,
// and which counts reads of the ready copies.
type slowApply struct {
	AppRuntime
	during func()
	reads  atomic.Int32
}

func (r *slowApply) ApplyAppWorkload(ctx context.Context, namespace string, workload *k8s.AppWorkload) error {
	r.during()
	return r.AppRuntime.ApplyAppWorkload(ctx, namespace, workload)
}

func (r *slowApply) AppReadyReplicas(ctx context.Context, namespace, name string) (int32, error) {
	r.reads.Add(1)
	return r.AppRuntime.AppReadyReplicas(ctx, namespace, name)
}

// A single host stops the old copy inside the apply, and the route (so readiness) only moves as the
// rollout wait ends: the gap must include the first and close on the last sample.
func TestDiskDeploy_GapCoversTheApplyAndClosesOnTheLastSample(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.gapPoll = 40 * time.Millisecond // a tick cannot see the end of the rollout before the last sample does
	key := testDeployNamespace + "/" + k8s.AppObjectName(app.Name)
	kube.AppAvailable[key] = 1
	svc.runtime = &slowApply{AppRuntime: kube, during: func() {
		kube.SetAppAvailable(key, 0)
		time.Sleep(250 * time.Millisecond)
	}}
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		kube.SetAppAvailable(key, 1)
		return nil
	}
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	report := deploys.getByID(returned.ID).Spec.Report
	if report == nil || report.Switch == nil {
		t.Fatalf("a disk app's deploy reports its switch: %+v", report)
	}
	if got := report.Switch.GapMillis; got < 150 {
		t.Errorf("gap %d ms: the copy was down for 250 ms inside the apply", got)
	}
}

func TestDiskDeploy_ARolloutThatEndsLeavesNoSamplerRunning(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.gapPoll = time.Millisecond
	kube.AppAvailable[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)] = 1
	counter := &slowApply{AppRuntime: kube, during: func() {}}
	svc.runtime = counter
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	assertSamplerStopped(t, counter)
}

func TestDiskDeploy_AnUnreadableAppBeforeTheSwitchGetsNoMeter(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	kube.AppAvailableErr = errors.New("api server down")
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	svc.gapMu.Lock()
	defer svc.gapMu.Unlock()
	if len(svc.gapMeters) != 0 {
		t.Errorf("no reading, no meter: %d left", len(svc.gapMeters))
	}
}

// A meter whose deploy never reached its watch, and one left by an earlier try of the same deploy, are ended
// when the next disk deploy begins; neither keeps a sampler.
func TestBeginGapMeter_EndsStaleAndRepeatedMeters(t *testing.T) {
	app := sampleDiskApp()
	svc, _, kube := newDiskDeployService(t, app, 20)
	kube.AppAvailable[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)] = 1
	finished := func(began time.Time) *gapMeter {
		meter := newGapMeter(began)
		close(meter.done)
		return meter
	}
	stale, previous := finished(time.Now().Add(-2*gapMeterLifetime)), finished(time.Now())
	svc.gapMeters = map[string]*gapMeter{"old-deploy": stale, "same-deploy": previous}
	svc.beginGapMeter(context.Background(), "same-deploy", testDeployNamespace, k8s.AppObjectName(app.Name), app)
	defer svc.dropGapMeter("same-deploy")
	svc.gapMu.Lock()
	defer svc.gapMu.Unlock()
	if _, kept := svc.gapMeters["old-deploy"]; kept {
		t.Error("a meter older than its lifetime is dropped")
	}
	if svc.gapMeters["same-deploy"] == previous {
		t.Error("a retried deploy starts its meter over")
	}
	select {
	case <-stale.stop:
	default:
		t.Error("the stale meter's sampler was not told to stop")
	}
	select {
	case <-previous.stop:
	default:
		t.Error("the replaced meter's sampler was not told to stop")
	}
}

func TestRecordSwitch_KeepsWhatTheReportAlreadySays(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, _ := newDiskDeployService(t, app, 20)
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	deploy := deploys.getByID(returned.ID)
	deploy.Spec.Report = &apphost.DeployReport{Stage: apphost.StageRollout}
	svc.recordSwitch(deploy, 1500*time.Millisecond)
	stored := deploys.getByID(returned.ID).Spec.Report
	if stored == nil || stored.Stage != apphost.StageRollout || stored.Switch == nil || stored.Switch.GapMillis != 1500 {
		t.Errorf("report %+v: the switch is added to what was there", stored)
	}
}

func TestDiskDeploy_AFailureAfterTheApplyStopsTheSampler(t *testing.T) {
	app := sampleDiskApp()
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.gapPoll = time.Millisecond
	kube.AppAvailable[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)] = 1
	counter := &slowApply{AppRuntime: kube, during: func() {}}
	svc.runtime = counter
	svc.domainSync = func(context.Context, string, *apphost.App) error { return errors.New("route refused") }
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	assertSamplerStopped(t, counter)
}

func TestDiskDeploy_AWatchThisReplicaDoesNotHoldStopsTheSampler(t *testing.T) {
	app := sampleDiskApp()
	svc, _, kube := newDiskDeployService(t, app, 20)
	svc.gapPoll = time.Millisecond
	key := testDeployNamespace + "/" + k8s.AppObjectName(app.Name)
	kube.AppAvailable[key] = 1
	counter := &slowApply{AppRuntime: kube, during: func() {}}
	svc.runtime = counter
	svc.beginGapMeter(context.Background(), "dep-x", testDeployNamespace, k8s.AppObjectName(app.Name), app)
	svc.releasing.Store(true) // a stopping replica refuses to claim the watch
	svc.watch(context.Background(), apphost.Deploy{ID: "dep-x", AppID: app.ID, ProjectID: app.ProjectID}, testDeployNamespace, app.Name)
	assertSamplerStopped(t, counter)
	svc.gapMu.Lock()
	defer svc.gapMu.Unlock()
	if len(svc.gapMeters) != 0 {
		t.Errorf("%d meters left", len(svc.gapMeters))
	}
}

func TestBeginGapMeter_ASamplerEndsOnItsOwnAtTheLifetime(t *testing.T) {
	app := sampleDiskApp()
	svc, _, kube := newDiskDeployService(t, app, 20)
	svc.gapLifetime = 20 * time.Millisecond
	kube.AppAvailable[testDeployNamespace+"/"+k8s.AppObjectName(app.Name)] = 1
	svc.beginGapMeter(context.Background(), "dep-y", testDeployNamespace, k8s.AppObjectName(app.Name), app)
	meter := svc.takeGapMeter("dep-y")
	select {
	case <-meter.done:
	case <-time.After(2 * time.Second):
		t.Fatal("a sampler nobody ended must stop at its lifetime")
	}
}

func assertSamplerStopped(t *testing.T, counter *slowApply) {
	t.Helper()
	before := counter.reads.Load()
	time.Sleep(30 * time.Millisecond)
	if after := counter.reads.Load(); after != before {
		t.Errorf("the sampler kept reading: %d reads", after-before)
	}
}
