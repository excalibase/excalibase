package service

// How a deploy is held to account (EXC-907): a pre-deploy command that must
// pass before anything switches, a rollout that must become healthy within its
// time, and a report that tells the customer why when it does not.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// preDeployResumeGrace is how long past its limit a pre-deploy run is still
// presumed alive, since another replica may be running it.
const preDeployResumeGrace = 2 * time.Minute

// startWithPreDeploy records the deploy as waiting on its command and hands the
// run, then the switch, to the watch: nothing runs inside the request.
func (s *AppDeployService) startWithPreDeploy(ctx context.Context, deploy *apphost.Deploy, app, target *apphost.App,
	render k8s.AppRenderOptions, commit func(context.Context) error, namespace, name string) (*apphost.Deploy, func(), error) {
	oneOff, err := k8s.RenderPreDeploy(namespace, target, s.resolver, render)
	if err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	timeout := deploy.Config.PreDeployTimeout()
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &apphost.PreDeployRun{
		Status: apphost.PreDeployRunning, StartedAt: time.Now().UTC(), TimeoutSeconds: int(timeout / time.Second)}})
	watched := *deploy
	before := func(ctx context.Context, d *apphost.Deploy) bool {
		return s.preDeployThenSwitch(ctx, d, oneOff, commit, namespace, name)
	}
	return deploy, func() { s.watchAfter(ctx, watched, namespace, app.Name, before) }, nil
}

// preDeployThenSwitch runs the command; only when it passes does it take the
// app's lease and switch. It answers false once the deploy has ended or been replaced.
func (s *AppDeployService) preDeployThenSwitch(ctx context.Context, deploy *apphost.Deploy, oneOff *k8s.AppWorkload,
	commit func(context.Context) error, namespace, name string) bool {
	run := *deploy.Spec.Report.PreDeploy
	result, err := s.runtime.RunPreDeploy(ctx, namespace, oneOff, deploy.Config.PreDeployTimeout())
	if ctx.Err() != nil {
		return false
	}
	secrets := secretValues(oneOff)
	reason := s.describePreDeploy(&run, result, err, secrets)
	if reason != "" {
		s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &run,
			Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded, Detail: "The pre-deploy command did not pass, so nothing was switched."}})
		s.fail(ctx, deploy, errors.New(reason), namespace, name)
		return false
	}
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout, PreDeploy: &run})
	return s.switchUnderLease(ctx, deploy, commit, namespace, name)
}

// describePreDeploy fills in the run from what happened and returns why the deploy must stop, or "" to go on.
func (s *AppDeployService) describePreDeploy(run *apphost.PreDeployRun, result k8s.PreDeployResult, err error, secrets []string) string {
	now := time.Now().UTC()
	run.FinishedAt = &now
	run.Output = apphost.ScrubSecrets(apphost.TailLines(result.Output, apphost.MaxPreDeployOutputLines, apphost.MaxPreDeployOutputBytes), secrets)
	switch {
	case err != nil:
		log.Printf("pre-deploy: %v", err)
		run.Status = apphost.PreDeployFailed
		return "the pre-deploy command could not run: the platform could not start it"
	case result.Failure != "":
		run.Status = apphost.PreDeployFailed
		return "the pre-deploy command could not run: " + apphost.ScrubSecrets(result.Failure, secrets)
	case result.TimedOut:
		run.Status = apphost.PreDeployTimedOut
		return fmt.Sprintf("the pre-deploy command timed out after %s", time.Duration(run.TimeoutSeconds)*time.Second)
	case result.ExitCode != 0:
		code := result.ExitCode
		run.Status, run.ExitCode = apphost.PreDeployFailed, &code
		return fmt.Sprintf("the pre-deploy command failed (exit code %d)%s", code, endOfOutput(run.Output))
	}
	zero := 0
	run.Status, run.ExitCode = apphost.PreDeploySucceeded, &zero
	return ""
}

func endOfOutput(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if line == "" {
		return ""
	}
	return ": " + line
}

// secretValues are the values that live in the env Secret: what a command must not echo into a report.
func secretValues(workload *k8s.AppWorkload) []string {
	if workload == nil || workload.EnvSecret == nil {
		return nil
	}
	values := make([]string, 0, len(workload.EnvSecret.Data))
	for _, value := range workload.EnvSecret.Data {
		values = append(values, string(value))
	}
	return values
}

// switchUnderLease takes the app's lease again, which the request let go, and
// switches only if this deploy is still the one wanted.
func (s *AppDeployService) switchUnderLease(ctx context.Context, deploy *apphost.Deploy, commit func(context.Context) error, namespace, name string) bool {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		s.fail(ctx, deploy, fmt.Errorf("the app was busy when the pre-deploy command finished: %w", err), namespace, name)
		return false
	}
	defer release()
	current, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, deploy.ID)
	if err != nil || current == nil || !isUnfinished(current.Status) {
		return false
	}
	if err := s.checkStart(ctx, deploy.ProjectID); err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return false
	}
	if err := commit(ctx); err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return false
	}
	s.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	return true
}

// resumePreDeploy leaves a run inside its time alone, since another replica may
// be running it, and fails one that outlived its limit: its process is gone.
func (s *AppDeployService) resumePreDeploy(ctx context.Context, deploy *apphost.Deploy, namespace string) bool {
	report := deploy.Spec.Report
	if report == nil || report.PreDeploy == nil || report.PreDeploy.Status != apphost.PreDeployRunning {
		return false
	}
	limit := time.Duration(report.PreDeploy.TimeoutSeconds)*time.Second + preDeployResumeGrace
	if time.Since(report.PreDeploy.StartedAt) < limit {
		return true
	}
	run := *report.PreDeploy
	run.Status = apphost.PreDeployFailed
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &run,
		Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded, Detail: "The pre-deploy command did not finish, so nothing was switched."}})
	s.fail(ctx, deploy, errors.New("the pre-deploy command was interrupted when the platform restarted; deploy again"),
		namespace, k8s.AppObjectName(deploy.Spec.AppName))
	return true
}

// saveReport keeps the report on the deploy and in the store; a store that cannot take it is logged, not fatal.
func (s *AppDeployService) saveReport(deploy *apphost.Deploy, report *apphost.DeployReport) {
	deploy.Spec.Report = report
	if err := s.deploys.UpdateReport(deploy.ID, report); err != nil {
		log.Printf("deploy %s: save its report: %v", deploy.ID, err)
	}
}

// failRollout ends a deploy that did not become healthy: it reads why from the
// copies it started, puts the previous deploy back, records both, and fails.
func (s *AppDeployService) failRollout(ctx context.Context, deploy *apphost.Deploy, cause error, namespace, name string) {
	report := apphost.DeployReport{Stage: apphost.StageRollout}
	if deploy.Spec.Report != nil {
		report.PreDeploy = deploy.Spec.Report.PreDeploy
	}
	tail, err := s.runtime.DeployLogTail(ctx, namespace, deploy.AppID, name, deploy.ID, apphost.MaxReportLogLines)
	if err != nil {
		log.Printf("deploy %s: read the log of its copies: %v", deploy.ID, err)
	}
	report.LogTail = apphost.TailLines(tail, apphost.MaxReportLogLines, apphost.MaxReportLogBytes)
	report.Rollback = s.rollBack(ctx, deploy, namespace, name)
	s.saveReport(deploy, &report)
	s.fail(ctx, deploy, cause, namespace, name)
}

func (s *AppDeployService) rollBack(ctx context.Context, deploy *apphost.Deploy, namespace, name string) *apphost.RollbackReport {
	previous := s.previousDeploy(deploy)
	if previous == nil {
		if err := s.runtime.RollBackAppWorkload(ctx, namespace, deploy.ID, nil, 0); err != nil {
			log.Printf("deploy %s: discard its copies: %v", deploy.ID, err)
		}
		return &apphost.RollbackReport{Outcome: apphost.RollbackNone, Detail: "There was no earlier deploy to go back to."}
	}
	failed := func(err error) *apphost.RollbackReport {
		log.Printf("deploy %s: restore revision %d: %v", deploy.ID, previous.Revision, err)
		return &apphost.RollbackReport{Outcome: apphost.RollbackFailed,
			Detail: fmt.Sprintf("Revision %d could not be put back: %v", previous.Revision, err)}
	}
	app, err := s.apps.Get(deploy.ProjectID, deploy.AppID)
	if err != nil || app == nil {
		return failed(fmt.Errorf("the app could not be read: %v", err))
	}
	restore, err := s.renderRestore(ctx, app, deploy, previous, namespace)
	if err != nil {
		return failed(err)
	}
	if err := s.runtime.RollBackAppWorkload(ctx, namespace, deploy.ID, restore, deploy.Config.DeployTimeout(s.timeout)); err != nil {
		return failed(err)
	}
	if app.Disk != nil {
		return &apphost.RollbackReport{Outcome: apphost.RollbackRestored,
			Detail: fmt.Sprintf("Revision %d was stopped to make room for this deploy, and is running again.", previous.Revision)}
	}
	return &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept,
		Detail: fmt.Sprintf("Revision %d kept serving. The new copies were removed.", previous.Revision)}
}

// previousDeploy is the newest earlier deploy that went live and can be run again.
func (s *AppDeployService) previousDeploy(deploy *apphost.Deploy) *apphost.Deploy {
	deploys, err := s.deploys.ListByApp(deploy.ProjectID, deploy.AppID, 50)
	if err != nil {
		log.Printf("deploy %s: list earlier deploys: %v", deploy.ID, err)
		return nil
	}
	for _, earlier := range deploys {
		if earlier.ID != deploy.ID && earlier.Revision < deploy.Revision && earlier.Status == apphost.DeployStatusSucceeded &&
			earlier.Kind != apphost.DeployKindResize && earlier.Config.Image != "" {
			return earlier
		}
	}
	return nil
}

// renderRestore renders the previous deploy as it ran: its frozen config under the
// failed deploy's name, at the plan's current size, carrying its own deploy id.
func (s *AppDeployService) renderRestore(ctx context.Context, app *apphost.App, failed, previous *apphost.Deploy, namespace string) (*k8s.AppWorkload, error) {
	cfg := previous.Config
	tierType, _, err := s.planTier(ctx, app.ProjectID, cfg.Replicas)
	if err != nil {
		return nil, err
	}
	cfg.Tier = tierType
	appName := failed.Spec.AppName
	if appName == "" {
		appName = app.Name
	}
	target := cfg.ToApp(app.ID, app.ProjectID, appName)
	target.Disk = app.Disk
	render := s.render
	render.EnvRevision = strconv.Itoa(previous.Revision)
	render.DeployID = previous.ID
	render.ReusePinnedImages = s.pinningOn(ctx) && cfg.ImagePull == apphost.ImagePullPublic
	if render.PullAuth, err = s.pullAuth(app, cfg.Image); err != nil {
		return nil, err
	}
	volumes, readDigest, err := s.imageVolumes(ctx, app.ProjectID, cfg.Image)
	if err != nil {
		return nil, err
	}
	render.ImageVolumes = volumes
	if readDigest != "" && !strings.Contains(cfg.Image, "@") {
		target.Image = apphost.PinImage(cfg.Image, readDigest)
	}
	return k8s.RenderAppWorkload(namespace, target, s.resolver, render)
}

// clearStage records that a deploy that went live stopped nowhere, keeping what its pre-deploy command printed.
func (s *AppDeployService) clearStage(deploy *apphost.Deploy) {
	if deploy.Spec.Report == nil || deploy.Spec.Report.Stage == "" {
		return
	}
	cleared := *deploy.Spec.Report
	cleared.Stage = ""
	s.saveReport(deploy, &cleared)
}
