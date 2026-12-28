package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func appWithPreDeploy() *apphost.App {
	app := sampleDeployApp()
	app.PreDeployCommand = []string{"migrate", "up"}
	return app
}

func reportOf(t *testing.T, deploys *fakeDeployStore, id string) *apphost.DeployReport {
	t.Helper()
	deploy := deploys.getByID(id)
	if deploy == nil || deploy.Spec.Report == nil {
		t.Fatalf("deploy %s has no report: %+v", id, deploy)
	}
	return deploy.Spec.Report
}

func TestPreDeploy_RunsBeforeAnythingIsAppliedAndTheDeployThenSucceeds(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.PreDeployResult = k8s.PreDeployResult{Output: "applied 2 migrations\n"}

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	deploy := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)

	pre, apply := callIndex(kube.Calls, "RunPreDeploy:"), callIndex(kube.Calls, "ApplyAppWorkload:")
	if pre < 0 || apply < 0 || pre > apply {
		t.Fatalf("the pre-deploy command must run before the workload is applied: pre %d apply %d (%v)", pre, apply, kube.Calls)
	}
	run := kube.PreDeployRuns[0].Deployment.Spec.Template.Spec.Containers[0]
	if strings.Join(run.Args, " ") != "migrate up" {
		t.Errorf("ran %v, want the pre-deploy command", run.Args)
	}
	report := reportOf(t, deploys, deploy.ID)
	if report.PreDeploy == nil || report.PreDeploy.Status != apphost.PreDeploySucceeded || !strings.Contains(report.PreDeploy.Output, "applied 2 migrations") {
		t.Errorf("report %+v", report.PreDeploy)
	}
	if report.PreDeploy.FinishedAt == nil || report.PreDeploy.ExitCode == nil || *report.PreDeploy.ExitCode != 0 {
		t.Errorf("a finished run records when it ended and its exit code: %+v", report.PreDeploy)
	}
	if report.Stage != "" {
		t.Errorf("a deploy that succeeded did not stop anywhere, stage %q", report.Stage)
	}
}

func TestPreDeploy_AFailingCommandStopsTheDeployAndSwitchesNothing(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.PreDeployResult = k8s.PreDeployResult{ExitCode: 3, Output: "ERROR: relation \"users\" already exists\n"}
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = 1

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)

	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Fatalf("nothing may be applied after a failed pre-deploy command: %v", kube.Calls)
	}
	if callIndex(kube.Calls, "RollBackAppWorkload:") >= 0 || callIndex(kube.Calls, "CreateAppDisk:") >= 0 {
		t.Errorf("nothing was switched, so nothing is rolled back or created: %v", kube.Calls)
	}
	if !strings.Contains(failed.FailureReason, "pre-deploy command failed") || !strings.Contains(failed.FailureReason, "exit code 3") {
		t.Errorf("reason %q must say the pre-deploy command failed and how", failed.FailureReason)
	}
	report := reportOf(t, deploys, failed.ID)
	if report.Stage != apphost.StagePreDeploy || report.PreDeploy.Status != apphost.PreDeployFailed || *report.PreDeploy.ExitCode != 3 {
		t.Errorf("report %+v %+v", report, report.PreDeploy)
	}
	if !strings.Contains(report.PreDeploy.Output, "already exists") {
		t.Errorf("the output is the customer's evidence, got %q", report.PreDeploy.Output)
	}
	if report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackNotNeeded {
		t.Errorf("rollback %+v, want nothing-switched", report.Rollback)
	}
	if got := deploys.appStatusOf(app.ID); got != apphost.StatusRunning {
		t.Errorf("the previous deploy keeps serving, app status %q", got)
	}
}

func TestPreDeploy_ATimedOutCommandIsReportedAsSuch(t *testing.T) {
	app := appWithPreDeploy()
	app.PreDeployTimeoutSeconds = 45
	svc, deploys, kube := newDeployTestService(t, app)
	var budget time.Duration
	kube.PreDeployFunc = func(_ context.Context, _ string, _ *k8s.AppWorkload, timeout time.Duration) (k8s.PreDeployResult, error) {
		budget = timeout
		return k8s.PreDeployResult{TimedOut: true, Output: "still going"}, nil
	}
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if budget != 45*time.Second {
		t.Errorf("the command was given %s, want the app's 45s", budget)
	}
	if !strings.Contains(failed.FailureReason, "pre-deploy command timed out after 45s") {
		t.Errorf("reason %q", failed.FailureReason)
	}
	if got := reportOf(t, deploys, failed.ID).PreDeploy.Status; got != apphost.PreDeployTimedOut {
		t.Errorf("status %q", got)
	}
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Error("a timed out command switches nothing")
	}
}

func TestPreDeploy_ACommandThatCouldNotRunFailsTheDeployWithTheCause(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.PreDeployResult = k8s.PreDeployResult{Failure: "ErrImagePull: pull access denied"}
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if !strings.Contains(failed.FailureReason, "pre-deploy command could not run") || !strings.Contains(failed.FailureReason, "its image could not be pulled") {
		t.Errorf("reason %q", failed.FailureReason)
	}
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Error("nothing may be applied")
	}
}

func TestPreDeploy_AnInfrastructureErrorFailsTheDeployWithoutLeakingIt(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.PreDeployErr = fmt.Errorf("dial tcp 10.0.0.9:6443: connection refused")
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if !strings.Contains(failed.FailureReason, "pre-deploy command could not run") {
		t.Errorf("reason %q", failed.FailureReason)
	}
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Error("nothing may be applied")
	}
}

func TestPreDeploy_TheOutputNeverCarriesASecretValue(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.resolver = secretResolver{}
	app.Env = []apphost.EnvVar{{Name: "STRIPE_KEY", Kind: apphost.KindSecret, Secret: ptr(apphost.AppSecretRef(app.ProjectID, app.ID, "STRIPE_KEY"))}}
	svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID].Env = app.Env
	kube.PreDeployResult = k8s.PreDeployResult{ExitCode: 1, Output: "printing the value one-off-marker failed\n"}

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	out := reportOf(t, deploys, failed.ID).PreDeploy.Output
	if strings.Contains(out, "one-off-marker") || strings.Contains(failed.FailureReason, "one-off-marker") {
		t.Fatalf("a secret value reached the report: %q / %q", out, failed.FailureReason)
	}
	if !strings.Contains(out, "failed") {
		t.Errorf("the rest of the output must stay, got %q", out)
	}
}

type secretResolver struct{}

func (secretResolver) ResolveReference(string, apphost.ResolvedReference) (string, error) {
	return "", fmt.Errorf("not used")
}
func (secretResolver) ResolveSecret(string, apphost.SecretRef) (string, error) {
	return "one-off-marker", nil
}

func (secretResolver) ResolveShared(string, string) (string, error) {
	return "", apphost.ErrSharedVariableUnknown
}

func ptr[T any](value T) *T { return &value }

func TestPreDeploy_AnAppWithNoCopiesRunsNoCommand(t *testing.T) {
	app := appWithPreDeploy()
	app.Replicas = 0
	svc, deploys, kube := newDeployTestService(t, app)
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
	if callIndex(kube.Calls, "RunPreDeploy:") >= 0 {
		t.Error("a stopped app has no new image to migrate for")
	}
}

func TestPreDeploy_TheDeployIsPendingWhileTheCommandRuns(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	var queued []func()
	svc.async = func(f func()) { queued = append(queued, f) }

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	if returned.Status != apphost.DeployStatusPending {
		t.Fatalf("status %q: the call must not wait for the command", returned.Status)
	}
	if returned.Spec.Report == nil || returned.Spec.Report.Stage != apphost.StagePreDeploy ||
		returned.Spec.Report.PreDeploy == nil || returned.Spec.Report.PreDeploy.Status != apphost.PreDeployRunning {
		t.Fatalf("the customer must see the command running: %+v", returned.Spec.Report)
	}
	if callIndex(kube.Calls, "RunPreDeploy:") >= 0 || callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Fatal("nothing runs inside the request")
	}
	if len(queued) != 1 {
		t.Fatalf("the command runs in the background, queued %d", len(queued))
	}
	queued[0]()
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusSucceeded)
}

func TestPreDeploy_ANewerDeployCancelsTheRunningCommandWithoutFailingItself(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	started := make(chan struct{})
	kube.PreDeployFunc = func(ctx context.Context, _ string, _ *k8s.AppWorkload, _ time.Duration) (k8s.PreDeployResult, error) {
		close(started)
		<-ctx.Done()
		return k8s.PreDeployResult{}, ctx.Err()
	}
	svc.async = func(f func()) { go f() }
	first, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	<-started
	kube.PreDeployFunc = nil
	second, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, second.ID, apphost.DeployStatusSucceeded)
	if got := deploys.getByID(first.ID).Status; got != apphost.DeployStatusSuperseded {
		t.Errorf("the first deploy is replaced, not failed: %s", got)
	}
}

func TestRedeploy_RunsTheCommandTheEarlierDeployFroze(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	first, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, first.ID, apphost.DeployStatusSucceeded)
	stored := svc.apps.(*fakeAppStoreForDeploy).apps[app.ProjectID+"/"+app.ID]
	stored.PreDeployCommand = []string{"migrate", "down"}

	kube.PreDeployRuns = nil
	again, err := svc.RedeployApp(context.Background(), app.ProjectID, app.ID, first.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, deploys, again.ID, apphost.DeployStatusSucceeded)
	if len(kube.PreDeployRuns) != 1 || strings.Join(kube.PreDeployRuns[0].Deployment.Spec.Template.Spec.Containers[0].Args, " ") != "migrate up" {
		t.Fatalf("a redeploy runs what the deploy ran, got %v", kube.PreDeployRuns)
	}
}

// --- an unhealthy rollout rolls back ---

func seedServingDeploy(t *testing.T, deploys *fakeDeployStore, app *apphost.App, image string) *apphost.Deploy {
	t.Helper()
	cfg := apphost.ConfigFromApp(app)
	cfg.Image = image
	deploy := &apphost.Deploy{
		ID: "dep-prev", AppID: app.ID, ProjectID: app.ProjectID, Image: image, Config: cfg,
		Kind: apphost.DeployKindDeploy, Spec: apphost.DeploySpec{AppName: app.Name},
		Status: apphost.DeployStatusPending, CreatedBy: "dev-0", CreatedAt: time.Now().UTC().Add(-time.Hour),
	}
	if err := deploys.Create(deploy); err != nil {
		t.Fatal(err)
	}
	deploys.finishSeeded(deploy.ID)
	return deploy
}

func TestRolloutFailure_RestoresThePreviousDeployAndSaysWhatBecameOfIt(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	previous := seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: storefront CrashLoopBackOff: back-off", k8s.ErrAppRollout)
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = 1
	kube.LogTail = "storefront-abc: panic: cannot connect to the database\nstorefront-abc: exiting"

	returned, err := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)

	if len(kube.RollBacks) != 1 || kube.RollBacks[0] == nil {
		t.Fatalf("the previous deploy must be restored, rollbacks %v", kube.RollBacks)
	}
	restored := kube.RollBacks[0]
	if got := restored.Deployment.Spec.Template.Spec.Containers[0].Image; !strings.HasSuffix(got, "1.4.1") {
		t.Errorf("restored image %q, want the previous deploy's", got)
	}
	if restored.Deployment.Annotations["excalibase.io/app-deploy"] != previous.ID {
		t.Errorf("the restored workload must carry the previous deploy's id, got %v", restored.Deployment.Annotations)
	}
	report := reportOf(t, deploys, failed.ID)
	if report.Stage != apphost.StageRollout {
		t.Errorf("stage %q", report.Stage)
	}
	if !strings.Contains(report.LogTail, "cannot connect to the database") {
		t.Errorf("the last log lines are why: %q", report.LogTail)
	}
	if report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackPreviousKept || !strings.Contains(report.Rollback.Detail, fmt.Sprint(previous.Revision)) {
		t.Errorf("rollback %+v", report.Rollback)
	}
	if got := deploys.appStatusOf(app.ID); got != apphost.StatusRunning {
		t.Errorf("app status %q: the previous deploy serves", got)
	}
}

func TestRolloutFailure_AnAppWithADiskIsToldItWasRestoredNotKept(t *testing.T) {
	app := sampleDeployApp()
	app.ID = "app-deploy1"
	app.Disk = &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetDiskLimits(fixedDiskLimit{maxBytes: 3 << 30})
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	kube.AppAvailable[rolloutKey(app, testDeployNamespace)] = 1
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if got := reportOf(t, deploys, failed.ID).Rollback.Outcome; got != apphost.RollbackRestored {
		t.Errorf("outcome %q: with a disk the old copy was stopped, so it was restored", got)
	}
}

func TestRolloutFailure_WithNoEarlierDeployThereIsNothingToRestore(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	report := reportOf(t, deploys, failed.ID)
	if report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackNone {
		t.Errorf("rollback %+v", report.Rollback)
	}
	if got := deploys.appStatusOf(app.ID); got != apphost.StatusFailed {
		t.Errorf("nothing serves, app status %q", got)
	}
}

func TestRolloutFailure_AFailedRestoreIsReportedNotHidden(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	seedServingDeploy(t, deploys, app, "ghcr.io/acme/storefront:1.4.1")
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	kube.RollBackErr = fmt.Errorf("the cluster refused")
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	report := reportOf(t, deploys, failed.ID)
	if report.Rollback == nil || report.Rollback.Outcome != apphost.RollbackFailed || !strings.Contains(report.Rollback.Detail, "contact support (ref ") {
		t.Errorf("rollback %+v", report.Rollback)
	}
}

func TestRolloutFailure_ALogTailTheCustomerCannotUseIsLeftOutNotAnError(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	kube.LogTailErr = fmt.Errorf("pods are gone")
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if got := reportOf(t, deploys, failed.ID).LogTail; got != "" {
		t.Errorf("log tail %q", got)
	}
}

func TestRolloutFailure_TheLogTailIsCappedToTheLastLines(t *testing.T) {
	app := sampleDeployApp()
	svc, deploys, kube := newDeployTestService(t, app)
	kube.AppRolloutErr[rolloutKey(app, testDeployNamespace)] = fmt.Errorf("%w: boom", k8s.ErrAppRollout)
	var lines []string
	for i := 0; i < 200; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	kube.LogTail = strings.Join(lines, "\n")
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	failed := waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	got := reportOf(t, deploys, failed.ID).LogTail
	if strings.Count(got, "\n")+1 != apphost.MaxReportLogLines || !strings.HasSuffix(got, "line 199") {
		t.Errorf("want the last %d lines, got %d lines ending %q", apphost.MaxReportLogLines, strings.Count(got, "\n")+1, got[max(0, len(got)-20):])
	}
}

func TestDeployTimeout_TheAppsOwnTimeoutIsTheRolloutBudget(t *testing.T) {
	app := sampleDeployApp()
	app.DeployTimeoutSeconds = 90
	svc, deploys, kube := newDeployTestService(t, app)
	var budget time.Duration
	kube.AppRolloutFunc = rolloutTimesOut(&budget)
	returned, _ := svc.DeployApp(context.Background(), app.ProjectID, app.ID, "dev-1")
	waitForDeployStatus(t, deploys, returned.ID, apphost.DeployStatusFailed)
	if budget != 90*time.Second {
		t.Errorf("rollout watched for %s, want 90s", budget)
	}
}

// --- a pre-deploy command whose process died ---

func seedPreDeployRun(t *testing.T, deploys *fakeDeployStore, app *apphost.App, startedAgo time.Duration) *apphost.Deploy {
	t.Helper()
	deploy := seedUnfinishedDeploy(t, deploys, app, apphost.DeployStatusPending)
	deploys.UpdateReport(deploy.ID, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &apphost.PreDeployRun{
		Status: apphost.PreDeployRunning, StartedAt: time.Now().Add(-startedAgo), TimeoutSeconds: 300}})
	return deploy
}

func TestResume_APreDeployRunAnotherReplicaIsWorkingOnIsLeftAlone(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	svc.SetReplicaID("pod-b")
	deploy := seedPreDeployRun(t, deploys, app, time.Minute)
	deploys.takeOver(deploy.ID, "pod-a", time.Minute) // pod-a's claim is live: it is still running the command
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := deploys.getByID(deploy.ID).Status; got != apphost.DeployStatusPending {
		t.Errorf("a run its owner is still working on was settled, status %s", got)
	}
	if callIndex(kube.Calls, "WaitForAppRollout:") >= 0 {
		t.Error("nothing was applied, so there is no rollout to wait for")
	}
}

func TestResume_APreDeployRunPastItsLimitIsFailedAsInterrupted(t *testing.T) {
	app := appWithPreDeploy()
	svc, deploys, kube := newDeployTestService(t, app)
	deploy := seedPreDeployRun(t, deploys, app, time.Hour)
	if err := svc.ResumeRollouts(context.Background()); err != nil {
		t.Fatal(err)
	}
	failed := waitForDeployStatus(t, deploys, deploy.ID, apphost.DeployStatusFailed)
	if !strings.Contains(failed.FailureReason, "pre-deploy command was interrupted") {
		t.Errorf("reason %q", failed.FailureReason)
	}
	if callIndex(kube.Calls, "ApplyAppWorkload:") >= 0 {
		t.Error("nothing is switched")
	}
}

func TestSecretValuesIncludeEachResolvedSharedValue(t *testing.T) {
	workload := &k8s.AppWorkload{
		EnvSecret:    &corev1.Secret{Data: map[string][]byte{"URL": []byte("postgres://u:p4ss@h/db")}},
		SharedValues: []string{"p4ss"},
	}
	got := secretValues(workload)
	if !slices.Contains(got, "p4ss") || !slices.Contains(got, "postgres://u:p4ss@h/db") {
		t.Fatalf("secretValues = %v, want the whole value and the bare shared one", got)
	}
	if got := secretValues(&k8s.AppWorkload{SharedValues: []string{"p4ss"}}); !slices.Contains(got, "p4ss") {
		t.Fatalf("shared values are scrubbed even when the workload carries no env Secret: %v", got)
	}
}
