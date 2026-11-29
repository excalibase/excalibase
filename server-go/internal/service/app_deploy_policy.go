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
func (s *AppDeployService) startWithPreDeploy(ctx context.Context, deploy *apphost.Deploy, target *apphost.App,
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
	return deploy, func() { s.watchAfter(ctx, watched, namespace, target.Name, before) }, nil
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
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &run})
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
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout, PreDeploy: deploy.Spec.Report.PreDeploy})
	return true
}

// resumePreDeploy settles a deploy whose pre-deploy stage the process that ran it
// did not finish. A run still inside its time is left alone, since another
// replica may be running it, unless this is the boot sweep: nothing is running
// here yet, so what was left pending is dead. A deploy whose command passed but
// whose switch was never recorded is rolled back, not watched: nothing proves
// its copies were applied.
func (s *AppDeployService) resumePreDeploy(ctx context.Context, deploy *apphost.Deploy, namespace string, atBoot bool) bool {
	report := deploy.Spec.Report
	if report == nil || report.PreDeploy == nil || report.Stage != apphost.StagePreDeploy {
		return false
	}
	run := report.PreDeploy
	name := k8s.AppObjectName(deploy.Spec.AppName)
	interrupted := errors.New("the deploy was interrupted when the platform restarted; deploy again")
	switch run.Status {
	case apphost.PreDeployRunning:
		limit := time.Duration(run.TimeoutSeconds)*time.Second + preDeployResumeGrace
		if !atBoot && time.Since(run.StartedAt) < limit {
			return true
		}
		settled := *run
		settled.Status = apphost.PreDeployFailed
		s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &settled,
			Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded, Detail: "The pre-deploy command did not finish, so nothing was switched."}})
		s.fail(ctx, deploy, errors.New("the pre-deploy command was interrupted when the platform restarted; deploy again"), namespace, name)
		return true
	case apphost.PreDeploySucceeded:
		if !atBoot && run.FinishedAt != nil && time.Since(*run.FinishedAt) < preDeployResumeGrace {
			return true
		}
		s.failRollout(ctx, deploy, interrupted, namespace, name)
		return true
	}
	return false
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
// Putting back is a start like any other, so it takes the app's lease and
// repeats the checks a deploy makes; a check that fails does nothing and says so.
func (s *AppDeployService) failRollout(ctx context.Context, deploy *apphost.Deploy, cause error, namespace, name string) {
	report := apphost.DeployReport{Stage: apphost.StageRollout}
	if deploy.Spec.Report != nil {
		report.PreDeploy = deploy.Spec.Report.PreDeploy
	}
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		report.Rollback = notRestored(fmt.Errorf("the app was busy: %w", err))
		s.saveReport(deploy, &report)
		s.fail(ctx, deploy, cause, namespace, name)
		return
	}
	defer release()
	if current, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, deploy.ID); err != nil || current == nil || !isUnfinished(current.Status) {
		return // replaced or ended meanwhile: the workload is not this deploy's to touch
	}
	report.LogTail = s.failureLog(ctx, deploy, namespace, name)
	if err := s.checkStart(ctx, deploy.ProjectID); err != nil {
		report.Rollback = notRestored(err)
	} else {
		report.Rollback = s.rollBack(ctx, deploy, namespace)
	}
	s.saveReport(deploy, &report)
	s.fail(ctx, deploy, cause, namespace, name)
}

func notRestored(cause error) *apphost.RollbackReport {
	return &apphost.RollbackReport{Outcome: apphost.RollbackFailed,
		Detail: "The previous deploy was not put back, and the new copies were left as they are: " + cause.Error()}
}

// failureLog is the end of the log of the copies this deploy started, with the app's
// secret values taken out; a log that cannot be scrubbed is left out, not shown.
func (s *AppDeployService) failureLog(ctx context.Context, deploy *apphost.Deploy, namespace, name string) string {
	tail, err := s.runtime.DeployLogTail(ctx, namespace, deploy.AppID, name, deploy.ID, apphost.MaxReportLogLines)
	if err != nil {
		log.Printf("deploy %s: read the log of its copies: %v", deploy.ID, err)
		return ""
	}
	secrets, err := s.deploySecretValues(namespace, deploy)
	if err != nil {
		log.Printf("deploy %s: its log is left out, its secrets are unknown: %v", deploy.ID, err)
		return ""
	}
	return apphost.ScrubSecrets(apphost.TailLines(tail, apphost.MaxReportLogLines, apphost.MaxReportLogBytes), secrets)
}

// deploySecretValues renders the workload the deploy froze, only to read the values its env holds.
func (s *AppDeployService) deploySecretValues(namespace string, deploy *apphost.Deploy) ([]string, error) {
	render := s.render
	render.DeployID, render.EnvRevision = deploy.ID, strconv.Itoa(deploy.Revision)
	target := deploy.Config.ToApp(deploy.AppID, deploy.ProjectID, deploy.Spec.AppName)
	workload, err := k8s.RenderAppWorkload(namespace, target, s.resolver, render)
	if err != nil {
		return nil, err
	}
	return secretValues(workload), nil
}

func (s *AppDeployService) rollBack(ctx context.Context, deploy *apphost.Deploy, namespace string) *apphost.RollbackReport {
	previous, replicas := s.previousDeploy(deploy)
	if previous == nil || replicas == 0 {
		return s.stopFailedCopies(ctx, deploy, namespace, previous)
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
	restore, err := s.renderRestore(ctx, app, deploy, previous, replicas, namespace)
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

// stopFailedCopies is the rollback with nothing running to go back to: a first
// deploy, or one after which the app ran no copies. The failing copies are
// stopped, so they do not crash-loop on the customer's quota; the log is in the report.
func (s *AppDeployService) stopFailedCopies(ctx context.Context, deploy *apphost.Deploy, namespace string, previous *apphost.Deploy) *apphost.RollbackReport {
	if err := s.runtime.RollBackAppWorkload(ctx, namespace, deploy.ID, nil, 0); err != nil {
		log.Printf("deploy %s: stop its copies: %v", deploy.ID, err)
		return &apphost.RollbackReport{Outcome: apphost.RollbackFailed, Detail: "The new copies could not be stopped: " + err.Error()}
	}
	if previous != nil {
		return &apphost.RollbackReport{Outcome: apphost.RollbackNone,
			Detail: fmt.Sprintf("Revision %d ran no copies, so none is serving. The new copies were stopped.", previous.Revision)}
	}
	return &apphost.RollbackReport{Outcome: apphost.RollbackNone, Detail: "There was no earlier deploy to go back to. The new copies were stopped."}
}

// previousDeploy is the newest earlier deploy that went live and can be run
// again, and how many copies the app ran after the newest earlier success of any
// kind: a resize since then changed the count, not the config.
func (s *AppDeployService) previousDeploy(deploy *apphost.Deploy) (*apphost.Deploy, int) {
	deploys, err := s.deploys.ListByApp(deploy.ProjectID, deploy.AppID, 50)
	if err != nil {
		log.Printf("deploy %s: list earlier deploys: %v", deploy.ID, err)
		return nil, 0
	}
	var previous *apphost.Deploy
	replicas := -1
	for _, earlier := range deploys {
		if earlier.ID == deploy.ID || earlier.Revision >= deploy.Revision || earlier.Status != apphost.DeployStatusSucceeded {
			continue
		}
		if replicas < 0 {
			replicas = earlier.Config.Replicas
		}
		if earlier.Kind != apphost.DeployKindResize && earlier.Config.Image != "" {
			previous = earlier
			break
		}
	}
	return previous, max(replicas, 0)
}

// renderRestore renders the previous deploy as it ran: its frozen config under the
// failed deploy's name, at the size the app has now held to the plan's limit,
// carrying its own deploy id.
func (s *AppDeployService) renderRestore(ctx context.Context, app *apphost.App, failed, previous *apphost.Deploy, replicas int, namespace string) (*k8s.AppWorkload, error) {
	cfg := previous.Config
	tierType, tier, err := s.planTier(ctx, app.ProjectID, 0)
	if err != nil {
		return nil, err
	}
	cfg.Tier, cfg.Replicas = tierType, min(replicas, tier.MaxReplicas)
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
