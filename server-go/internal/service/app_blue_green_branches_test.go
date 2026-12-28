package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

var errSlotStep = errors.New("injected")

// runtimeWithoutSlots hides the slot methods of the runtime, as an older runtime would.
type runtimeWithoutSlots struct{ AppRuntime }

// reportWriteRefused refuses to write a report.
type reportWriteRefused struct{ apphost.DeployStore }

func (reportWriteRefused) UpdateReport(string, *apphost.DeployReport) error { return errSlotStep }

// slotSweepNoList cannot list the projects.
type slotSweepNoList struct{ storage.InstanceStore }

func (slotSweepNoList) FindAll() ([]*domain.DatabaseInstance, error) { return nil, errSlotStep }

func captureLog(t *testing.T) func() string {
	t.Helper()
	var out bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(previous) })
	return out.String
}

func greenWorkload(app *apphost.App) *k8s.AppWorkload {
	replicas := int32(app.Replicas)
	return &k8s.AppWorkload{Deployment: &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:   greenName(app),
			Labels: map[string]string{k8s.AppLabelName: app.Name},
		},
		Spec: appsv1.DeploymentSpec{Replicas: &replicas},
	}}
}

// slotRun is the idle-slot deploy of an app that serves from blue, ready to be driven step by step.
func slotRun(t *testing.T, svc *AppDeployService, kube *k8s.MockClient, app *apphost.App, standby time.Duration) slotDeploy {
	t.Helper()
	state, err := kube.AppSlotState(context.Background(), testDeployNamespace, app)
	if err != nil {
		t.Fatal(err)
	}
	kube.Calls = nil
	return slotDeploy{
		plan:      strategyPlan{slots: kube, state: state, kind: apphost.StrategyBlueGreen, standby: standby},
		app:       app,
		target:    app,
		workload:  greenWorkload(app),
		namespace: testDeployNamespace,
	}
}

func TestPlanStrategy_ARuntimeWithoutSlotsRollsAndSaysWhyOnlyWhenAsked(t *testing.T) {
	svc, _, _, app := blueGreenService(t, true, nil)
	svc.runtime = runtimeWithoutSlots{svc.runtime}
	cfg := apphost.ConfigFromApp(app)
	deploy := &apphost.Deploy{ProjectID: app.ProjectID, AppID: app.ID}
	plan, err := svc.planStrategy(context.Background(), deploy, cfg, app, testDeployNamespace)
	if err != nil || plan.kind != apphost.StrategyRolling || plan.unavailable != apphost.UnavailableRuntime || plan.slots != nil {
		t.Fatalf("asked: %+v, %v", plan, err)
	}
	cfg.DeployStrategy = apphost.StrategyRolling
	plan, err = svc.planStrategy(context.Background(), deploy, cfg, app, testDeployNamespace)
	if err != nil || plan.unavailable != "" {
		t.Fatalf("not asked: %+v, %v", plan, err)
	}
}

func TestPlanStrategy_AnUnreadableLiveSlotFailsThePlanAndTheDeploy(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("state", errSlotStep)
	_, err := svc.planStrategy(context.Background(), &apphost.Deploy{}, apphost.ConfigFromApp(app), app, testDeployNamespace)
	if !errors.Is(err, errSlotStep) || !strings.Contains(err.Error(), "which copy of the app serves") {
		t.Fatalf("err %v", err)
	}
	deploy, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-2")
	if err != nil {
		t.Fatalf("DeployApp: %v", err)
	}
	if got := deploys.getByID(deploy.ID); got.Status != apphost.DeployStatusFailed || !strings.Contains(got.FailureReason, "contact support (ref ") {
		t.Fatalf("a deploy that cannot read the live slot must fail saying so: %q %q", got.Status, got.FailureReason)
	}
	if called(kube, "Slot:apply") || called(kube, "Slot:flip") {
		t.Errorf("something ran without knowing which copy serves: %v", kube.Calls)
	}
}

func TestWhyNotBlueGreen_AnAppWithNoEarlierSuccessfulDeployHasNoLiveVersion(t *testing.T) {
	svc, _, _, app := blueGreenService(t, true, nil)
	state := k8s.AppSlotState{Live: k8s.SlotBlue, Deploys: map[k8s.AppSlot]string{k8s.SlotBlue: "x"}}
	stranger := &apphost.Deploy{ProjectID: app.ProjectID, AppID: "another-app", Revision: 5}
	if got := svc.whyNotBlueGreen(context.Background(), stranger, apphost.ConfigFromApp(app), app, state); got != apphost.UnavailableNoLiveVersion {
		t.Errorf("got %q", got)
	}
}

func TestStartSlotDeploy_ADiskStopsTheDeployBeforeAnythingIsWritten(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	run := slotRun(t, svc, kube, app, 15*time.Minute)
	run.workload.Disk = &corev1.PersistentVolumeClaim{}
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	got, watch, err := svc.startSlotDeploy(context.Background(), deploy, run)
	if err != nil || watch != nil || got == nil {
		t.Fatalf("%v, watch %v, %v", got, watch != nil, err)
	}
	if status := deploys.getByID(deploy.ID).Status; status != apphost.DeployStatusFailed {
		t.Errorf("status %q", status)
	}
	if called(kube, "Slot:") {
		t.Errorf("the cluster was written: %v", kube.Calls)
	}
}

func TestStartLiveScale_ADiskOrAFailedApplyFailsTheDeploy(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	run := slotRun(t, svc, kube, app, 0)
	run.plan.stopLive = true
	withDisk := run
	withDisk.workload = greenWorkload(app)
	withDisk.workload.Disk = &corev1.PersistentVolumeClaim{}
	first := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	if _, watch, err := svc.startLiveScale(context.Background(), first, withDisk); err != nil || watch != nil {
		t.Fatalf("disk: watch %v, %v", watch != nil, err)
	}
	if status := deploys.getByID(first.ID).Status; status != apphost.DeployStatusFailed {
		t.Errorf("disk: status %q", status)
	}
	kube.ApplyAppWorkloadErr = errSlotStep
	second := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	if _, watch, err := svc.startLiveScale(context.Background(), second, run); err != nil || watch != nil {
		t.Fatalf("apply: watch %v, %v", watch != nil, err)
	}
	got := deploys.getByID(second.ID)
	if got.Status != apphost.DeployStatusFailed || !strings.Contains(got.FailureReason, "contact support (ref ") {
		t.Errorf("status %q: %s", got.Status, got.FailureReason)
	}
}

func TestBlueGreen_AStopOfAnAppOnGreenThatNeverGetsReadyFailsTheDeployOnGreen(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	secondDeploy(t, svc, app) // green serves
	changed := *app
	changed.Replicas, changed.DeployStrategy = 0, apphost.StrategyRolling
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID] = &changed
	kube.AppRolloutErr[testDeployNamespace+"/"+greenName(app)] = errors.New("never settled")
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed || !strings.Contains(deploy.FailureReason, "contact support (ref ") {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
}

func TestBlueGreen_AFailedStartOfTheNewCopiesIsReportedAndTheIdleSlotRemoved(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("apply", errSlotStep)
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed || !strings.Contains(deploy.FailureReason, "contact support (ref ") {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if !called(kube, "Slot:discard") {
		t.Errorf("the idle slot was not removed: %v", kube.Calls)
	}
	if kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotBlue {
		t.Error("traffic moved")
	}
}

func TestBlueGreen_ANewSlotThatCannotBeRemovedIsSaidSoAndStopsAtItsTimeLimit(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("apply", errSlotStep)
	kube.SetSlotError("discard", errors.New("delete refused"))
	logged := captureLog(t)
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusFailed {
		t.Fatalf("status %q", deploy.Status)
	}
	if rollback := deploy.Spec.Report.Rollback; rollback == nil || !strings.Contains(rollback.Detail, "could not be removed") {
		t.Errorf("rollback %+v", rollback)
	}
	if !strings.Contains(logged(), "remove its new copies") {
		t.Errorf("the failed removal was not logged: %q", logged())
	}
}

func TestStartIdleSlot_EachStepThatFailsStopsWithItsOwnMessage(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)

	run := slotRun(t, svc, kube, app, 15*time.Minute)
	kube.SetSlotError("mark", errSlotStep)
	if err := svc.startIdleSlot(context.Background(), deploy, run); err == nil || !strings.Contains(err.Error(), "time to stop") {
		t.Errorf("mark: %v", err)
	}
	kube.SetSlotError("mark", nil)

	run.render.PullAuth = &k8s.RegistryAuth{Registry: "registry.example.com", Username: "u", Password: "p"}
	if err := svc.startIdleSlot(context.Background(), deploy, run); !errors.Is(err, errPullAuthChanged) {
		t.Errorf("pull auth: %v", err)
	}
	run.render.PullAuth = nil

	svc.SetDomainSync(func(context.Context, string, *apphost.App) error { return errSlotStep })
	if err := svc.startIdleSlot(context.Background(), deploy, run); !errors.Is(err, errSlotStep) || !strings.Contains(err.Error(), "domain") {
		t.Errorf("domain sync: %v", err)
	}
	svc.SetDomainSync(nil)
	if err := svc.startIdleSlot(context.Background(), deploy, run); err != nil {
		t.Errorf("nothing failing: %v", err)
	}
}

func TestRetireEarlierStandbyReport_NeedsAnEarlierDeployAndSaysSoEvenWhenTheWriteFails(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	run := slotRun(t, svc, kube, app, 15*time.Minute)
	current := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	run.plan.state.Deploys = map[k8s.AppSlot]string{}
	svc.retireEarlierStandbyReport(current, run) // nothing recorded as serving: nothing to retire
	if got := deploys.getByID(current.ID).Spec.Report; got != nil {
		t.Errorf("a report was written with nothing to retire: %+v", got)
	}

	earlier := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(earlier.ID, &apphost.DeployReport{Strategy: &apphost.StrategyReport{Phase: apphost.PhaseStandby}})
	run.plan.state.Deploys = map[k8s.AppSlot]string{k8s.SlotBlue: earlier.ID}
	svc.deploys = reportWriteRefused{deploys}
	logged := captureLog(t)
	svc.retireEarlierStandbyReport(current, run)
	if !strings.Contains(logged(), "mark its report retired") {
		t.Errorf("the failed write was swallowed: %q", logged())
	}
	if phase := deploys.getByID(earlier.ID).Spec.Report.Strategy.Phase; phase != apphost.PhaseStandby {
		t.Errorf("phase %q changed although the write failed", phase)
	}
}

func TestStillCurrent_AnUnreadableDeployIsNotCurrent(t *testing.T) {
	svc, deploys, _, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	if !svc.stillCurrent(pending) {
		t.Fatal("an unfinished deploy is current")
	}
	deploys.getErr = errSlotStep
	logged := captureLog(t)
	if svc.stillCurrent(pending) {
		t.Error("a deploy that cannot be read back was taken as current")
	}
	if !strings.Contains(logged(), "read it back") {
		t.Errorf("not logged: %q", logged())
	}
}

// pendingSlotRun is a started slot deploy that has not ended, and the idle-slot run that goes with it.
func pendingSlotRun(t *testing.T) (*AppDeployService, *fakeDeployStore, *k8s.MockClient, *apphost.App, *apphost.Deploy, slotDeploy) {
	t.Helper()
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	run := slotRun(t, svc, kube, app, 15*time.Minute)
	return svc, deploys, kube, app, seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling), run
}

func TestApplyAndFlip_DoNothingForADeployThatEnded(t *testing.T) {
	svc, deploys, kube, _, deploy, run := pendingSlotRun(t)
	svc.deploys = everFinishedStore{DeployStore: deploys}
	ctx := context.Background()
	if proceed, err := svc.applyUnderLease(ctx, deploy, run); proceed || err != nil {
		t.Errorf("apply: proceed %v, %v", proceed, err)
	}
	if _, proceed, err := svc.flipUnderLease(ctx, deploy, run); proceed || err != nil {
		t.Errorf("flip: proceed %v, %v", proceed, err)
	}
	svc.flipSlot(ctx, deploy, run)
	if called(kube, "Slot:") {
		t.Errorf("an ended deploy wrote to the cluster: %v", kube.Calls)
	}
	if status := deploys.getByID(deploy.ID).Status; status != apphost.DeployStatusRolling {
		t.Errorf("an ended deploy was finished again: %q", status)
	}
}

func TestApplyAndFlip_RefuseWhileTheAppIsBusy(t *testing.T) {
	svc, _, kube, _, deploy, run := pendingSlotRun(t)
	svc.claimer, svc.deployLeaseWait = busyClaimer{}, 0
	ctx := context.Background()
	if _, err := svc.applyUnderLease(ctx, deploy, run); !errors.Is(err, ErrProjectOperationRunning) || !strings.Contains(err.Error(), "ready to start") {
		t.Errorf("apply: %v", err)
	}
	if _, _, err := svc.flipUnderLease(ctx, deploy, run); !errors.Is(err, ErrProjectOperationRunning) || !strings.Contains(err.Error(), "ready to switch") {
		t.Errorf("flip: %v", err)
	}
	if called(kube, "Slot:") {
		t.Errorf("a busy app was written: %v", kube.Calls)
	}
}

func TestApplyAndFlip_RefuseWhileTheOwnerIsSuspended(t *testing.T) {
	svc, _, kube, app, deploy, run := pendingSlotRun(t)
	guardFor(t, svc, app.ProjectID, suspendedTestOrg)
	ctx := context.Background()
	if _, err := svc.applyUnderLease(ctx, deploy, run); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("apply: %v", err)
	}
	if _, _, err := svc.flipUnderLease(ctx, deploy, run); !errors.Is(err, orgguard.ErrOrgSuspended) {
		t.Errorf("flip: %v", err)
	}
	if called(kube, "Slot:") {
		t.Errorf("a suspended owner's app was written: %v", kube.Calls)
	}
}

func TestBlueGreen_AnEarlierNameThatCannotBePrunedDoesNotUndoTheSwitch(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.AppPruneErr = errSlotStep
	logged := captureLog(t)
	deploy := deploys.getByID(secondDeploy(t, svc, app).ID)
	if deploy.Status != apphost.DeployStatusSucceeded || kube.LiveSlotOf(testDeployNamespace, app.Name) != k8s.SlotGreen {
		t.Fatalf("%q: %s", deploy.Status, deploy.FailureReason)
	}
	if !strings.Contains(logged(), "earlier name") {
		t.Errorf("the failed prune was swallowed: %q", logged())
	}
}

func TestStopAndMarkOldSlot_AFailureIsLoggedForTheSweepAndNeverFailsTheDeploy(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	ctx := context.Background()
	run := slotRun(t, svc, kube, app, 0)
	kube.SetSlotError("stop", errSlotStep)
	logged := captureLog(t)
	svc.stopOldSlotWhenNothingIsKept(ctx, deploy, run)
	if !strings.Contains(logged(), "stop the old copies") {
		t.Errorf("stop failure not logged: %q", logged())
	}
	if status := deploys.getByID(deploy.ID).Status; status != apphost.DeployStatusRolling {
		t.Errorf("a failed stop changed the deploy to %q", status)
	}
	run.plan.standby = time.Minute
	kube.Calls = nil
	svc.stopOldSlotWhenNothingIsKept(ctx, deploy, run)
	if called(kube, "Slot:stop") {
		t.Error("a deploy that keeps a standby stopped the old copies at once")
	}
	kube.SetSlotError("mark", errSlotStep)
	svc.markOldSlot(ctx, run, time.Now())
	if !strings.Contains(logged(), "no stop time yet") {
		t.Errorf("mark failure not logged: %q", logged())
	}
}

func TestAbortSlot_DoesNothingForAFencedWatchAndFailsWithoutRemovingWhenTheAppIsBusyOrTheDeployEnded(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	run := slotRun(t, svc, kube, app, 15*time.Minute)
	cause := errors.New("copies never ready")

	fencedCtx, _ := fencedWatch()
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	svc.abortSlot(fencedCtx, deploy, run, cause)
	if status := deploys.getByID(deploy.ID).Status; status != apphost.DeployStatusRolling || called(kube, "Slot:") {
		t.Errorf("a fenced watch acted: %q, %v", status, kube.Calls)
	}

	busy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	svc.claimer, svc.deployLeaseWait = busyClaimer{}, 0
	svc.abortSlot(context.Background(), busy, run, cause)
	svc.claimer = newInProcessOperationClaimer()
	got := deploys.getByID(busy.ID)
	if got.Status != apphost.DeployStatusFailed || !strings.Contains(got.FailureReason, "contact support (ref ") || called(kube, "Slot:discard") {
		t.Errorf("busy: %q %q, calls %v", got.Status, got.FailureReason, kube.Calls)
	}

	ended := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	svc.deploys = everFinishedStore{DeployStore: deploys}
	svc.abortSlot(context.Background(), ended, run, cause)
	svc.deploys = deploys
	if status := deploys.getByID(ended.ID).Status; status != apphost.DeployStatusRolling || called(kube, "Slot:discard") {
		t.Errorf("ended: %q, %v", status, kube.Calls)
	}
}

func TestSettleSlotDeploy_LeavesTheDeployForTheNextSweepWhenItCannotDecide(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	deploy := deploys.getByID(pending.ID)
	ctx := context.Background()
	slots := svc.runtime.(SlotRuntime)
	logged := captureLog(t)

	svc.claimer, svc.deployLeaseWait = busyClaimer{}, 0
	svc.settleSlotDeploy(ctx, deploy, slots, app, testDeployNamespace)
	svc.claimer = newInProcessOperationClaimer()
	if !strings.Contains(logged(), "the app is busy") {
		t.Errorf("busy not logged: %q", logged())
	}
	kube.SetSlotError("state", errSlotStep)
	svc.settleSlotDeploy(ctx, deploy, slots, app, testDeployNamespace)
	kube.SetSlotError("state", nil)
	if !strings.Contains(logged(), "read the app's slots") {
		t.Errorf("state failure not logged: %q", logged())
	}
	if status := deploys.getByID(pending.ID).Status; status != apphost.DeployStatusRolling {
		t.Errorf("status %q: an undecided deploy must stay unfinished", status)
	}
}

func TestSettleSlotDeploy_ACopyThatCannotBeRemovedStillFailsTheDeployThatNeverFlipped(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(pending.ID, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{Kind: apphost.StrategyBlueGreen, Phase: apphost.PhasePreparing}})
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, pending.ID)
	kube.SetSlotError("discard", errSlotStep)
	logged := captureLog(t)
	svc.settleSlotDeploy(context.Background(), deploys.getByID(pending.ID), svc.runtime.(SlotRuntime), app, testDeployNamespace)
	if status := deploys.getByID(pending.ID).Status; status != apphost.DeployStatusFailed {
		t.Errorf("status %q", status)
	}
	if !strings.Contains(logged(), "remove its new copies") {
		t.Errorf("not logged: %q", logged())
	}
}

func TestStampOldSlotAfterRestart_NeedsAnOldSlotAndLogsAFailedMark(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	slots := svc.runtime.(SlotRuntime)
	ctx := context.Background()
	kube.Calls = nil
	svc.stampOldSlotAfterRestart(ctx, deploy, slots, app, testDeployNamespace, k8s.AppSlotState{Live: k8s.SlotGreen, Deploys: map[k8s.AppSlot]string{k8s.SlotGreen: deploy.ID}})
	if called(kube, "Slot:mark") {
		t.Error("a slot that does not exist was stamped")
	}
	kube.SetSlotError("mark", errSlotStep)
	logged := captureLog(t)
	svc.stampOldSlotAfterRestart(ctx, deploy, slots, app, testDeployNamespace, k8s.AppSlotState{Live: k8s.SlotGreen, Deploys: map[k8s.AppSlot]string{k8s.SlotBlue: "old", k8s.SlotGreen: deploy.ID}})
	if !strings.Contains(logged(), "no stop time yet") {
		t.Errorf("not logged: %q", logged())
	}
}

func TestRetireExpiredStandbys_SweepsEachNamespaceOnceAndGoesOnPastAFailure(t *testing.T) {
	svc, _, kube, _ := blueGreenService(t, true, nil)
	ctx := context.Background()
	now := time.Now()

	svc.runtime = runtimeWithoutSlots{svc.runtime}
	if got := svc.RetireExpiredStandbys(ctx, now); got != 0 {
		t.Errorf("a runtime without slots retired %d", got)
	}
	svc.runtime = kube

	instances := svc.instances
	svc.instances = nil
	if got := svc.RetireExpiredStandbys(ctx, now); got != 0 || called(kube, "Slot:") {
		t.Errorf("no project list retired %d: %v", got, kube.Calls)
	}
	svc.instances = slotSweepNoList{instances}
	logged := captureLog(t)
	if got := svc.RetireExpiredStandbys(ctx, now); got != 0 || called(kube, "Slot:") || !strings.Contains(logged(), "list projects") {
		t.Errorf("a list that failed retired %d: %v, %q", got, kube.Calls, logged())
	}
	svc.instances = instances

	store := instances.(interface {
		FindAll() ([]*domain.DatabaseInstance, error)
	})
	all, _ := store.FindAll()
	extra := *all[0]
	extra.ProjectID = "same-namespace"
	empty := *all[0]
	empty.ProjectID, empty.Namespace = "no-namespace", ""
	svc.instances = slotSweepList{InstanceStore: instances, items: []*domain.DatabaseInstance{all[0], &extra, &empty}}
	kube.Calls = nil
	kube.SetSlotError("stamp", errSlotStep)
	kube.SetSlotError("retire", errors.New("retire refused"))
	svc.RetireExpiredStandbys(ctx, now)
	stamps, retires := 0, 0
	for _, call := range kube.Calls {
		switch call {
		case "Slot:stamp":
			stamps++
		case "Slot:retire":
			retires++
		}
	}
	if stamps != 1 || retires != 1 {
		t.Errorf("a namespace listed twice, and one with no name, were swept %d and %d times: %v", stamps, retires, kube.Calls)
	}
	if out := logged(); !strings.Contains(out, "standby sweep: stamp") || !strings.Contains(out, "retire refused") {
		t.Errorf("the failures were not logged: %q", out)
	}
}

type slotSweepList struct {
	storage.InstanceStore
	items []*domain.DatabaseInstance
}

func (l slotSweepList) FindAll() ([]*domain.DatabaseInstance, error) { return l.items, nil }

func TestServingWorkloadName_FallsBackToThePrimaryNameWithoutSlotsAndWaitsOutAnUnreadableSlot(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	ctx := context.Background()
	runtime := svc.runtime
	svc.runtime = runtimeWithoutSlots{runtime}
	if name, ok := svc.servingWorkloadName(ctx, deploy, app, testDeployNamespace); !ok || name != k8s.AppObjectName(app.Name) {
		t.Errorf("no slots: %q, %v", name, ok)
	}
	svc.runtime = runtime
	kube.SetSlotError("state", errSlotStep)
	logged := captureLog(t)
	if name, ok := svc.servingWorkloadName(ctx, deploy, app, testDeployNamespace); ok || name != "" {
		t.Errorf("unreadable: %q, %v", name, ok)
	}
	if !strings.Contains(logged(), "read which copy serves") {
		t.Errorf("not logged: %q", logged())
	}
}

func TestPlanAndAdmit_AnUnreadableLiveSlotEndsTheAdmissionNamingThePrimaryDeployment(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	kube.SetSlotError("state", errSlotStep)
	planned := &plannedDeploy{deploy: seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending), cfg: apphost.ConfigFromApp(app), target: app}
	_, name, err := svc.planAndAdmit(context.Background(), planned, testDeployNamespace)
	if !errors.Is(err, errSlotStep) || name != k8s.AppObjectName(app.Name) {
		t.Errorf("name %q, err %v", name, err)
	}
}

func TestResume_WaitsOnTheServingCopyAndLeavesTheDeployWhenItCannotTellWhichServes(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	pending := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	kube.SetSlotError("state", errSlotStep)
	kube.Calls = nil
	svc.resume(context.Background(), deploys.getByID(pending.ID))
	if called(kube, "WaitForAppRollout:") {
		t.Errorf("a deploy was watched without knowing what serves: %v", kube.Calls)
	}
	kube.SetSlotError("state", nil)
	svc.resume(context.Background(), deploys.getByID(pending.ID))
	if !slices.Contains(kube.Calls, "WaitForAppRollout:"+testDeployNamespace+"/"+k8s.AppObjectName(app.Name)) {
		t.Errorf("the serving blue copy was not waited on: %v", kube.Calls)
	}
}

func TestApplyIdleSlot_ARefusedStepRemovesTheIdleSlotUnderTheLeaseItHolds(t *testing.T) {
	svc, deploys, kube, app := blueGreenService(t, true, nil)
	run := slotRun(t, svc, kube, app, 15*time.Minute)
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	kube.SeedSlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen, deploy.ID)
	kube.SetSlotError("apply", errSlotStep)
	// Called alone, with no abortSlot after it: the removal here is what keeps a refused apply from leaving
	// a second set of copies when abortSlot cannot take the lease (it takes its own, later).
	if err := svc.applyIdleSlot(context.Background(), deploy, run); !errors.Is(err, errSlotStep) {
		t.Fatalf("err %v", err)
	}
	if _, exists := kube.SlotDeploy(testDeployNamespace, app.Name, k8s.SlotGreen); exists {
		t.Error("the idle slot was left behind by a refused apply")
	}
}
