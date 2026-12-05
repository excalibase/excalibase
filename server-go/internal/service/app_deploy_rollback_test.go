package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// suspendableOrg wires the service to a guard the test can flip mid-deploy.
func suspendableOrg(svc *AppDeployService, projectID string) *bool {
	suspended := false
	instances := svc.instances.(*fakestore.Instances)
	instances.Items[projectID].OrgID = suspendedTestOrg
	svc.SetOrgGuard(orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{suspendedTestOrg: suspended}, nil
	}))
	return &suspended
}

func latestDeployID(t *testing.T, deploys *fakeDeployStore, app *apphost.App) string {
	t.Helper()
	latest, err := deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil || latest == nil {
		t.Fatalf("latest deploy: %v %v", latest, err)
	}
	return latest.ID
}

func TestPreDeploy_AnOrgSuspendedWhileTheCommandRanSwitchesNothing(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	suspended := suspendableOrg(svc, app.ProjectID)
	kube.PreDeployFunc = func(context.Context, string, *k8s.AppWorkload, time.Duration) (k8s.PreDeployResult, error) {
		*suspended = true
		return k8s.PreDeployResult{}, nil
	}
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Errorf("a suspended organisation's deploy must not start its copies: %v", kube.Calls)
	}
	if !strings.Contains(failed.FailureReason, "suspended") {
		t.Errorf("reason %q", failed.FailureReason)
	}
}

func TestPreDeploy_ADeployThatEndedWhileTheCommandRanSwitchesNothing(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	var deployID string
	kube.PreDeployFunc = func(context.Context, string, *k8s.AppWorkload, time.Duration) (k8s.PreDeployResult, error) {
		deployID = latestDeployID(t, deploys, app)
		if err := deploys.UpdateStatus(deployID, apphost.DeployStatusSuperseded, "", nil); err != nil {
			t.Error(err)
		}
		return k8s.PreDeployResult{}, nil
	}
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Errorf("a deploy that was replaced while its command ran must not switch: %v", kube.Calls)
	}
	if got := deploys.getByID(deployID).Status; got != apphost.DeployStatusSuperseded {
		t.Errorf("status %s: the replaced deploy keeps the verdict it was given", got)
	}
}

func TestRolloutFailure_ASuspendedOrgIsNotRestoredAndSaysSo(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	suspended := suspendableOrg(svc, app.ProjectID)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		*suspended = true
		return fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	}
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 0 {
		t.Errorf("a suspended organisation's old copies must not be started again: %v", kube.RollBacks)
	}
	rollback := reportOf(t, deploys, failed.ID).Rollback
	if rollback == nil || rollback.Outcome != apphost.RollbackFailed || !strings.Contains(rollback.Detail, "suspended") {
		t.Errorf("rollback %+v", rollback)
	}
}

func TestRolloutFailure_ADeployReplacedMeanwhileIsNotRolledBack(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutFunc = func(context.Context, string, string, string, time.Duration) error {
		_ = deploys.UpdateStatus(latestDeployID(t, deploys, app), apphost.DeployStatusSuperseded, "", nil)
		return fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	}
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	if len(kube.RollBacks) != 0 {
		t.Errorf("a newer deploy owns the workload now, nothing may be put back: %v", kube.RollBacks)
	}
}

func seedResize(t *testing.T, deploys *fakeDeployStore, app *apphost.App, replicas int) {
	t.Helper()
	cfg := apphost.ConfigFromApp(app)
	cfg.Replicas = replicas
	now := time.Now().UTC()
	resize := &apphost.Deploy{ID: "dep-resize", AppID: app.ID, ProjectID: app.ProjectID, Image: cfg.Image, Config: cfg,
		Kind: apphost.DeployKindResize, Status: apphost.DeployStatusSucceeded, CreatedBy: "dev-0", CreatedAt: now, FinishedAt: &now}
	if err := deploys.Create(resize); err != nil {
		t.Fatal(err)
	}
	deploys.finishSeeded(resize.ID)
}

func TestRolloutFailure_TheRestoreRunsTheCountTheAppHasNowNotTheOneItWasDeployedWith(t *testing.T) {
	app := sampleDeployApp()
	app.Tier, app.Replicas = domain.Standard, 1
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	seedResize(t, deploys, app, 3)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	app.Replicas = 3
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID].Replicas = 3
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 1 || kube.RollBacks[0] == nil {
		t.Fatalf("rollbacks %v", kube.RollBacks)
	}
	if got := *kube.RollBacks[0].Deployment.Spec.Replicas; got != 3 {
		t.Errorf("restored %d copies, the app was resized to 3", got)
	}
}

func TestRolloutFailure_TheRestoreIsHeldToThePlansLimit(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app) // Free: one copy at most
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	seedResize(t, deploys, app, 5)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 1 || kube.RollBacks[0] == nil {
		t.Fatalf("rollbacks %v", kube.RollBacks)
	}
	if got := *kube.RollBacks[0].Deployment.Spec.Replicas; got != 1 {
		t.Errorf("restored %d copies, the plan allows 1", got)
	}
}

func TestRolloutFailure_APreviousDeployThatRanNoCopiesIsNotCalledServing(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	seedResize(t, deploys, app, 0)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	rollback := reportOf(t, deploys, failed.ID).Rollback
	if rollback == nil || rollback.Outcome == apphost.RollbackPreviousKept || strings.Contains(rollback.Detail, "kept serving") {
		t.Errorf("nothing was serving before this deploy, so nothing kept serving: %+v", rollback)
	}
	if !strings.Contains(rollback.Detail, "no copies") {
		t.Errorf("the detail must say no copies ran: %+v", rollback)
	}
}

func TestRolloutFailure_TheLogTailNeverCarriesASecretValue(t *testing.T) {
	app := sampleDeployApp()
	app.Env = []apphost.EnvVar{{Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: ptr(apphost.AppSecretRef(app.ProjectID, app.ID, "STRIPE_KEY"))}}
	svc, deploys, kube := newDeployTestService(t, app)
	svc.resolver = secretResolver{}
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = errors.New("boom: " + k8s.ErrAppRollout.Error())
	kube.LogTail = "web-1: connecting with one-off-marker failed"
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	tail := reportOf(t, deploys, failed.ID).LogTail
	if strings.Contains(tail, "one-off-marker") {
		t.Fatalf("a secret value reached the log tail: %q", tail)
	}
	if !strings.Contains(tail, "failed") {
		t.Errorf("the rest of the log must stay: %q", tail)
	}
}

func TestResume_APreDeployRunWhoseClaimHolderIsGoneIsSettledAtOnce(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	deploys.takeOver(deploy.ID, "pod-gone", -time.Second) // its lease lapsed
	svc.sweepIfLeader(context.Background(), flagLeader{leading: true})
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	if !strings.Contains(failed.FailureReason, "interrupted") {
		t.Errorf("reason %q", failed.FailureReason)
	}
}

// The sweep a replica makes first no longer assumes that what it finds is dead.
func TestResume_AfterBootALiveRunOfAnotherReplicaIsStillLeftAlone(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	svc.SetReplicaID("pod-b")
	svc.sweepIfLeader(context.Background(), flagLeader{leading: true}) // the boot sweep
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	deploys.takeOver(deploy.ID, "pod-a", time.Minute)
	svc.sweepIfLeader(context.Background(), flagLeader{leading: true})
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusPending {
		t.Errorf("a live run was called dead by its absence, status %s", got)
	}
}

// A run whose owner stopped renewing is settled, once, by whichever replica sweeps next.
func TestResume_ARunWhoseOwnerStoppedRenewingIsSettledOnce(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	svc.SetReplicaID("pod-b")
	now := time.Now()
	deploys.now = func() time.Time { return now }
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	deploys.takeOver(deploy.ID, "pod-a", time.Minute)
	now = now.Add(2 * time.Minute) // pod-a died: nothing renewed its claim
	svc.sweepIfLeader(context.Background(), flagLeader{leading: true})
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
}

func TestResume_ADeployWhoseSwitchWasNeverRecordedIsRolledBackNotWatched(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	zero := 0
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &apphost.PreDeployRun{
		Status: apphost.PreDeploySucceeded, ExitCode: &zero, StartedAt: time.Now(), TimeoutSeconds: 300}})
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 1 {
		t.Errorf("nothing proves the copies were applied, so the previous deploy is put back: %v", kube.RollBacks)
	}
	if !strings.Contains(failed.FailureReason, "interrupted") {
		t.Errorf("reason %q", failed.FailureReason)
	}
}

func TestResume_ADeployStillPreparingItsSwitchFailsWithoutTouchingTheServingCopy(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePrepare})
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 0 || len(kube.AppWorkloads) != 0 {
		t.Errorf("nothing was switched, yet the serving copy was touched: rollbacks %v, workloads %v", kube.RollBacks, kube.AppWorkloads)
	}
	if !strings.Contains(failed.FailureReason, "interrupted") {
		t.Errorf("reason %q", failed.FailureReason)
	}
	if report := failed.Spec.Report; report == nil || report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackNotNeeded {
		t.Errorf("report %+v: nothing was switched, so no rollback was needed", report)
	}
}

func TestResume_APreparingDeployKeepsItsPreDeployResultAndIsNotRolledBack(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	zero := 0
	run := &apphost.PreDeployRun{Status: apphost.PreDeploySucceeded, ExitCode: &zero, StartedAt: time.Now(), TimeoutSeconds: 300}
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePrepare, PreDeploy: run})
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 0 {
		t.Errorf("rolled back a deploy that never switched: %v", kube.RollBacks)
	}
	if report := failed.Spec.Report; report == nil || report.PreDeploy == nil || report.PreDeploy.Status != apphost.PreDeploySucceeded {
		t.Errorf("the pre-deploy result was lost: %+v", report)
	}
}

func TestResume_ARollingDeployStillShowingPrepareIsWatchedNotFailed(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusRolling)
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePrepare})
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusSucceeded)
	if len(kube.RollBacks) != 0 {
		t.Errorf("a deploy that had begun switching was rolled back: %v", kube.RollBacks)
	}
}

func TestPreDeploy_TheReportSaysRolloutOnlyOnceTheSwitchHappened(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	var stageAtApply string
	kube.ApplyAppWorkloadFunc = func(context.Context, string, *k8s.AppWorkload) error {
		stageAtApply = deploys.getByID(latestDeployID(t, deploys, app)).Spec.Report.Stage
		return nil
	}
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	if stageAtApply != apphost.StagePreDeploy {
		t.Errorf("stage %q while the workload was being applied: until the switch is recorded the deploy has not reached the rollout", stageAtApply)
	}
}

func TestRolloutFailure_APauseDuringTheRestoreWaitIsNotRefusedAndTheAppEndsStopped(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.lifecycleLeaseWait = 0
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	var pauseErr error
	paused := false
	kube.AppRolloutFunc = func(ctx context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID != "dep-prev" {
			return fmt.Errorf("%w: boom", k8s.ErrAppRollout)
		}
		svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID].Status = apphost.StatusRunning
		_, pauseErr = svc.PauseApp(context.Background(), app.ProjectID, app.ID)
		paused = true
		<-ctx.Done() // the pause cancels the rollout it found
		return ctx.Err()
	}
	if _, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	if !paused {
		t.Fatal("the restore was never waited for")
	}
	if pauseErr != nil {
		t.Fatalf("the restore wait may not hold the app: the pause was refused with %v", pauseErr)
	}
	if got := svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID].Status; got != apphost.StatusStopped {
		t.Errorf("app status %q, want stopped", got)
	}
}

func TestResume_TheSettlementOfARunWhoseOwnerIsGoneDoesNotBlockTheSweep(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, _ := newDeployTestService(t, app)
	var queued []func()
	svc.async = func(f func()) { queued = append(queued, f) }
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	deploys.takeOver(deploy.ID, "pod-gone", -time.Second)
	svc.sweepIfLeader(context.Background(), flagLeader{leading: true})
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusPending {
		t.Fatalf("the settlement ran inside the sweep, status %s", got)
	}
	if _, watched := svc.active[app.ID]; !watched {
		t.Error("the settlement must be registered, so a pause or a newer deploy can cancel it")
	}
	for _, f := range queued {
		f()
	}
	waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
}

func TestSettleInterrupted_ADeployAnotherReplicaJustSwitchedIsLeftAlone(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	zero := 0
	run := &apphost.PreDeployRun{Status: apphost.PreDeploySucceeded, ExitCode: &zero, StartedAt: time.Now(), TimeoutSeconds: 300}
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: run})
	stale := deploys.getByID(deploy.ID) // what this replica read before the other one switched
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StageRollout, PreDeploy: run})
	if err := deploys.UpdateStatus(deploy.ID, apphost.DeployStatusRolling, "", nil); err != nil {
		t.Fatal(err)
	}
	svc.settleInterrupted(context.Background(), stale, testDeployNamespace, "app-storefront")
	if len(kube.RollBacks) != 0 {
		t.Errorf("a deploy that is now rolling out is being watched elsewhere, it must not be rolled back: %v", kube.RollBacks)
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusRolling {
		t.Errorf("status %s, want it left rolling", got)
	}
}

func TestPreDeploy_AFailureReasonNeverCarriesWhatTheCommandPrinted(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.PreDeployResult = k8s.PreDeployResult{ExitCode: 3, Output: "boom: password is hunter-two-two\n"}
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if strings.Contains(failed.FailureReason, "hunter") {
		t.Errorf("the reason is read by viewers, and the output is not: %q", failed.FailureReason)
	}
	if !strings.Contains(failed.FailureReason, "exit code 3") {
		t.Errorf("the exit code must stay: %q", failed.FailureReason)
	}
}

func TestRolloutFailure_ARestoredDeployThatNeverGetsHealthyIsReportedAsSuch(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	previous := seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutFunc = func(_ context.Context, _, _, deployID string, _ time.Duration) error {
		if deployID == previous.ID {
			return fmt.Errorf("%w: storefront did not become ready again", k8s.ErrAppRollout)
		}
		return fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	}
	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	rollback := reportOf(t, deploys, failed.ID).Rollback
	if rollback == nil || rollback.Outcome != apphost.RollbackFailed || !strings.Contains(rollback.Detail, "did not become healthy") {
		t.Errorf("a restore that is not healthy is not a kept deploy: %+v", rollback)
	}
}

func TestRolloutFailure_TheRestoredDiskClaimFollowsTheFlag(t *testing.T) {
	app := sampleDiskApp()
	app.Tier, app.Replicas = domain.Standard, 1
	svc, deploys, kube := newDiskDeployService(t, app, 20)
	svc.SetFeatureFlags(features.NewStatic(features.AppDiskRWOP))
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if len(kube.RollBacks) != 1 || kube.RollBacks[0] == nil || kube.RollBacks[0].Disk == nil {
		t.Fatalf("rollbacks %v", kube.RollBacks)
	}
	if got := kube.RollBacks[0].Disk.Spec.AccessModes[0]; got != corev1.ReadWriteOncePod {
		t.Errorf("the restored workload's claim is %v", got)
	}
}
