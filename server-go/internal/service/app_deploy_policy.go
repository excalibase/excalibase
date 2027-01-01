package service

// How a deploy is held to account (EXC-907): a pre-deploy command that must
// pass before anything switches, a rollout that must become healthy within its
// time, and a report that tells the customer why when it does not.

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// switchHooks are the two steps of a switch: readying the new copy, then committing it.
type switchHooks struct {
	prepare, commit func(context.Context) error
	// prepares is whether prepare does anything: only then the deploy is reported as getting ready.
	prepares bool
}

// preDeployTarget is the app a deploy renders and the options it renders with.
type preDeployTarget struct {
	app    *apphost.App
	render k8s.AppRenderOptions
}

// startWithPreDeploy records the deploy as waiting on its command and hands the
// run, then the switch, to the watch: nothing runs inside the request.
func (s *AppDeployService) startWithPreDeploy(ctx context.Context, deploy *apphost.Deploy, target preDeployTarget,
	hooks switchHooks, namespace, name string, steps *rolloutSteps) (*apphost.Deploy, func(), error) {
	oneOff, err := k8s.RenderPreDeploy(namespace, target.app, s.resolver, target.render)
	if err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return deploy, nil, nil
	}
	timeout := deploy.Config.PreDeployTimeout()
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &apphost.PreDeployRun{
		Status: apphost.PreDeployRunning, StartedAt: time.Now().UTC(), TimeoutSeconds: int(timeout / time.Second)}})
	watched := *deploy
	before := func(ctx context.Context, d *apphost.Deploy) bool {
		return s.preDeployThenSwitch(ctx, d, oneOff, hooks, namespace, name)
	}
	if steps != nil {
		withBefore := *steps
		withBefore.before = before
		return deploy, func() { s.watchWith(ctx, watched, namespace, withBefore) }, nil
	}
	return deploy, func() { s.watchAfter(ctx, watched, namespace, target.app.Name, before) }, nil
}

// preDeployThenSwitch runs the command; only when it passes does it take the
// app's lease and switch. It answers false once the deploy has ended or been replaced.
func (s *AppDeployService) preDeployThenSwitch(ctx context.Context, deploy *apphost.Deploy, oneOff *k8s.AppWorkload,
	hooks switchHooks, namespace, name string) bool {
	run := *deploy.Spec.Report.PreDeploy
	result, err := s.runtime.RunPreDeploy(ctx, namespace, oneOff, deploy.Config.PreDeployTimeout())
	if ctx.Err() != nil {
		return false
	}
	secrets := secretValues(oneOff)
	reason := s.describePreDeploy(deploy, &run, result, err, secrets)
	if reason != "" {
		s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &run,
			Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded, Detail: "The pre-deploy command did not pass, so nothing was switched."}})
		s.fail(ctx, deploy, said(reason), namespace, name)
		return false
	}
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &run})
	// The wait for the image on the node must not hold the app's lease: a new deploy or a domain change would be refused.
	if hooks.prepares {
		s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePrepare, PreDeploy: &run})
	}
	if err := hooks.prepare(ctx); err != nil {
		if ctx.Err() == nil {
			s.fail(ctx, deploy, err, namespace, name)
		}
		return false
	}
	return s.switchUnderLease(ctx, deploy, hooks.commit, namespace, name)
}

// describePreDeploy fills in the run from what happened and returns why the deploy must stop, or "" to go on.
func (s *AppDeployService) describePreDeploy(deploy *apphost.Deploy, run *apphost.PreDeployRun, result k8s.PreDeployResult, err error, secrets []string) string {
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
		log.Printf("deploy %s %s: the pre-deploy command could not run: %s", deploy.ID, refOf(deploy.ID), apphost.ScrubSecrets(result.Failure, secrets))
		why := customerReason(deploy.ID, fmt.Errorf(namedFormat, k8s.ErrAppRollout, result.Failure), s.internal.Names(deploy.Config.Image))
		return "the pre-deploy command could not run: " + strings.TrimPrefix(why, didNotStart)
	case result.TimedOut:
		run.Status = apphost.PreDeployTimedOut
		return fmt.Sprintf("the pre-deploy command timed out after %s", time.Duration(run.TimeoutSeconds)*time.Second)
	case result.ExitCode != 0:
		code := result.ExitCode
		run.Status, run.ExitCode = apphost.PreDeployFailed, &code
		return fmt.Sprintf("the pre-deploy command failed (exit code %d)", code)
	}
	zero := 0
	run.Status, run.ExitCode = apphost.PreDeploySucceeded, &zero
	return ""
}

// secretValues are the values that live in the env Secret: what a command must not echo into a report.
func secretValues(workload *k8s.AppWorkload) []string {
	if workload == nil {
		return nil
	}
	values := slices.Clone(workload.SharedValues)
	if workload.EnvSecret == nil {
		return values
	}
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
		s.fail(ctx, deploy, fmt.Errorf("the app was busy when the new version was ready to switch: %w", err), namespace, name)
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
	s.leavePrepareStage(deploy)
	if err := commit(ctx); err != nil {
		s.fail(ctx, deploy, err, namespace, name)
		return false
	}
	s.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	var preDeploy *apphost.PreDeployRun
	if deploy.Spec.Report != nil {
		preDeploy = deploy.Spec.Report.PreDeploy
	}
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout, PreDeploy: preDeploy})
	return true
}

// leavePrepareStage moves a deploy off the stage that recovery fails without a rollback, before the
// switch starts: from here a crash may have changed what runs, so recovery must roll back (after a command
// that passed) or watch the rollout (without one), as it always did.
func (s *AppDeployService) leavePrepareStage(deploy *apphost.Deploy) {
	report := deploy.Spec.Report
	if report == nil || report.Stage != apphost.StagePrepare {
		return
	}
	next := apphost.DeployReport{Stage: apphost.StageRollout, PreDeploy: report.PreDeploy}
	if report.PreDeploy != nil {
		next.Stage = apphost.StagePreDeploy
	}
	s.saveReport(deploy, &next)
}

// preDeployResumeGrace is how long past its limit a pre-deploy run nobody ever claimed is still
// presumed alive: a replica of the release before claims cannot be asked.
const preDeployResumeGrace = 2 * time.Minute

// stillInsideItsTime is whether a run that carries no claim can still belong to a live replica.
func stillInsideItsTime(run *apphost.PreDeployRun) bool {
	switch run.Status {
	case apphost.PreDeployRunning:
		return time.Since(run.StartedAt) < time.Duration(run.TimeoutSeconds)*time.Second+preDeployResumeGrace
	case apphost.PreDeploySucceeded:
		return run.FinishedAt != nil && time.Since(*run.FinishedAt) < preDeployResumeGrace
	}
	return false
}

// resumePreDeploy settles a deploy whose pre-deploy stage the replica that ran it
// did not finish. Whether that replica is gone is the claim's to say, not the
// clock's (only a run no replica ever claimed falls back to the clock): a replica running its command keeps renewing its claim, so a watch
// started here takes the deploy only once that claim has lapsed, and a run another
// replica is still working on is left alone. A deploy whose command passed but
// whose switch was never recorded is rolled back, not watched: nothing proves
// its copies were applied. The settlement runs as a watch does, off the sweep
// and cancellable by a pause or a newer deploy.
func (s *AppDeployService) resumePreDeploy(ctx context.Context, deploy *apphost.Deploy, namespace string) bool {
	report := deploy.Spec.Report
	if report != nil && report.Stage == apphost.StagePrepare && deploy.Status == apphost.DeployStatusPending {
		return s.resumePrepare(ctx, deploy, namespace)
	}
	if report == nil || report.PreDeploy == nil || report.Stage != apphost.StagePreDeploy {
		return false
	}
	name := k8s.AppObjectName(deploy.Spec.AppName)
	if !deploy.Claimed && stillInsideItsTime(report.PreDeploy) {
		return true // no replica ever claimed it: a pod from before claims may be running it
	}
	switch report.PreDeploy.Status {
	case apphost.PreDeployRunning:
		s.watchAfter(ctx, *deploy, namespace, deploy.Spec.AppName, func(ctx context.Context, d *apphost.Deploy) bool {
			s.settleUnfinishedRun(ctx, d, namespace, name)
			return false
		})
		return true
	case apphost.PreDeploySucceeded:
		s.watchAfter(ctx, *deploy, namespace, deploy.Spec.AppName, func(ctx context.Context, d *apphost.Deploy) bool {
			s.settleInterrupted(ctx, d, namespace, name)
			return false
		})
		return true
	}
	return false
}

// resumePrepare settles a deploy that was still getting its new copy ready beside the serving one: nothing
// was switched, so the serving copy is left as it is and the deploy fails without a rollback, which on a
// single host would replace the containers that still serve.
func (s *AppDeployService) resumePrepare(ctx context.Context, deploy *apphost.Deploy, namespace string) bool {
	name := k8s.AppObjectName(deploy.Spec.AppName)
	s.watchAfter(ctx, *deploy, namespace, deploy.Spec.AppName, func(ctx context.Context, d *apphost.Deploy) bool {
		if !s.stillPreparing(d) {
			return false
		}
		report := apphost.DeployReport{Stage: apphost.StagePrepare,
			Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded, Detail: "The new copy was still being made ready, so nothing was switched."}}
		if d.Spec.Report != nil {
			report.PreDeploy = d.Spec.Report.PreDeploy
		}
		s.saveReport(d, &report)
		s.fail(ctx, d, said("the deploy was interrupted when the platform restarted before it switched; deploy again"), namespace, name)
		return false
	})
	return true
}

// stillPreparing is whether the store, read under the claim, still has the deploy pending and getting
// its copy ready: another replica may have switched it since the sweeper listed it.
func (s *AppDeployService) stillPreparing(deploy *apphost.Deploy) bool {
	current, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, deploy.ID)
	if err != nil || current == nil {
		return false
	}
	report := current.Spec.Report
	return current.Status == apphost.DeployStatusPending && report != nil && report.Stage == apphost.StagePrepare
}

// settleUnfinishedRun fails a deploy whose pre-deploy command never reported back.
func (s *AppDeployService) settleUnfinishedRun(ctx context.Context, deploy *apphost.Deploy, namespace, name string) {
	settled := *deploy.Spec.Report.PreDeploy
	settled.Status = apphost.PreDeployFailed
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StagePreDeploy, PreDeploy: &settled,
		Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackNotNeeded, Detail: "The pre-deploy command did not finish, so nothing was switched."}})
	s.fail(ctx, deploy, said("the pre-deploy command was interrupted when the platform restarted; deploy again"), namespace, name)
}

// settleInterrupted rolls back a deploy that passed its command and was never recorded as
// switched, but only if the store still says so: another replica may have switched it since.
func (s *AppDeployService) settleInterrupted(ctx context.Context, deploy *apphost.Deploy, namespace, name string) {
	stillUnswitched := func(current *apphost.Deploy) bool {
		report := current.Spec.Report
		return current.Status == apphost.DeployStatusPending && report != nil && report.Stage == apphost.StagePreDeploy
	}
	s.rollBackFailedRollout(ctx, deploy, said("the deploy was interrupted when the platform restarted; deploy again"), namespace, name, stillUnswitched)
}

// saveReport keeps the report on the deploy and in the store; a store that cannot take it is logged, not fatal.
func (s *AppDeployService) saveReport(deploy *apphost.Deploy, report *apphost.DeployReport) {
	if s.fencedOut(deploy) {
		return
	}
	// How a deploy was asked to reach traffic is said once and stays on every later report of it (EXC-918).
	if report.Strategy == nil && deploy.Spec.Report != nil {
		report.Strategy = deploy.Spec.Report.Strategy
	}
	deploy.Spec.Report = report
	if err := s.deploys.UpdateReport(deploy.ID, report); err != nil {
		log.Printf("deploy %s: save its report: %v", deploy.ID, err)
	}
}

// notingImageRetries has the waits of a deploy say on it when its image is being fetched again.
func (s *AppDeployService) notingImageRetries(ctx context.Context, deploy *apphost.Deploy) context.Context {
	return k8s.OnImageRetry(ctx, func(why string) { s.noteImageRetry(deploy, why != "") })
}

// noteImageRetry says on a running deploy that its image is being fetched again, and takes that back.
func (s *AppDeployService) noteImageRetry(deploy *apphost.Deploy, again bool) {
	report := apphost.DeployReport{}
	if deploy.Spec.Report != nil {
		report = *deploy.Spec.Report
	}
	if report.ImageRetry == again {
		return
	}
	report.ImageRetry = again
	s.saveReport(deploy, &report)
}

// failRollout ends a deploy that did not become healthy: it reads why from the
// copies it started, puts the previous deploy back, records both, and fails.
func (s *AppDeployService) failRollout(ctx context.Context, deploy *apphost.Deploy, cause error, namespace, name string) {
	s.rollBackFailedRollout(ctx, deploy, cause, namespace, name, nil)
}

// rollBackFailedRollout is failRollout; onlyIf, when set, is asked of the deploy as the store
// has it under the lease, and a deploy it refuses is left alone.
func (s *AppDeployService) rollBackFailedRollout(ctx context.Context, deploy *apphost.Deploy, cause error, namespace, name string,
	onlyIf func(*apphost.Deploy) bool) {
	if fenced(ctx) {
		return // another replica owns this deploy now: nothing here may touch it
	}
	report := apphost.DeployReport{Stage: apphost.StageRollout}
	if deploy.Spec.Report != nil {
		report.PreDeploy = deploy.Spec.Report.PreDeploy
	}
	switched, ok := s.switchBack(ctx, deploy, namespace, name, &report, onlyIf)
	if !ok {
		return
	}
	report.Rollback = switched.outcome
	if switched.wait {
		report.Rollback = s.awaitRestore(ctx, deploy, switched, namespace, name)
	}
	if fenced(ctx) {
		return // lost the claim while waiting: the replica that took over writes the report
	}
	s.saveReport(deploy, &report)
	if ctx.Err() != nil {
		return // cancelled while waiting: whoever cancelled has settled the deploy and the app
	}
	s.fail(ctx, deploy, cause, namespace, name)
}

// restoreStep is what switchBack did. With wait set the previous deploy was applied, and outcome
// is what to report once it is healthy; otherwise outcome is final.
type restoreStep struct {
	previous *apphost.Deploy
	wait     bool
	outcome  *apphost.RollbackReport
}

// switchBack takes the app's lease only for what must not race: the checks and the
// switch itself. It answers false when the deploy is not this one's to touch any more.
func (s *AppDeployService) switchBack(ctx context.Context, deploy *apphost.Deploy, namespace, name string,
	report *apphost.DeployReport, onlyIf func(*apphost.Deploy) bool) (restoreStep, bool) {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		return restoreStep{outcome: s.notRestored(deploy, fmt.Errorf("the app was busy: %w", err), namespace)}, true
	}
	defer release()
	current, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, deploy.ID)
	if err != nil || current == nil || !isUnfinished(current.Status) || (onlyIf != nil && !onlyIf(current)) {
		return restoreStep{}, false // replaced, ended or switched meanwhile: not this deploy's to touch
	}
	report.LogTail = s.failureLog(ctx, deploy, namespace, name)
	if err := s.checkStart(ctx, deploy.ProjectID); err != nil {
		return restoreStep{outcome: s.notRestored(deploy, err, namespace)}, true
	}
	return s.rollBack(ctx, deploy, namespace), true
}

// awaitRestore waits, outside the lease, for the restored deploy to be healthy. A pause,
// a deletion or a newer deploy cancels the wait, and the report says the restore was cut short.
func (s *AppDeployService) awaitRestore(ctx context.Context, deploy *apphost.Deploy, step restoreStep, namespace, name string) *apphost.RollbackReport {
	previous := step.previous
	err := s.runtime.WaitForAppRollout(ctx, namespace, name, previous.ID, deploy.Config.DeployTimeout(s.timeout))
	switch {
	case err == nil:
		return step.outcome
	case ctx.Err() != nil:
		return &apphost.RollbackReport{Outcome: apphost.RollbackFailed,
			Detail: fmt.Sprintf("Putting revision %d back was cut short, because the app was paused, deleted or deployed again.", previous.Revision)}
	}
	log.Printf("deploy %s %s: revision %d did not become healthy again: %v", deploy.ID, refOf(deploy.ID), previous.Revision, err)
	return &apphost.RollbackReport{Outcome: apphost.RollbackFailed,
		Detail: fmt.Sprintf("Revision %d was put back but did not become healthy: %s", previous.Revision, s.restoreWhy(deploy, previous, err, namespace))}
}

func (s *AppDeployService) notRestored(deploy *apphost.Deploy, cause error, namespace string) *apphost.RollbackReport {
	log.Printf("deploy %s %s: the previous deploy was not put back: %v", deploy.ID, refOf(deploy.ID), cause)
	return &apphost.RollbackReport{Outcome: apphost.RollbackFailed,
		Detail: "The previous deploy was not put back, and the new copies were left as they are: " +
			customerReason(deploy.ID, cause, false, namespace)}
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
	target.PreviewOf = deploy.Spec.PreviewOf
	target.PreviewDatabase = deploy.Spec.PreviewDatabase
	workload, err := k8s.RenderAppWorkload(namespace, target, s.resolver, render)
	if err != nil {
		return nil, err
	}
	return secretValues(workload), nil
}

func (s *AppDeployService) rollBack(ctx context.Context, deploy *apphost.Deploy, namespace string) restoreStep {
	previous, replicas := s.previousDeploy(deploy)
	if previous == nil || replicas == 0 {
		return restoreStep{outcome: s.stopFailedCopies(ctx, deploy, namespace, previous)}
	}
	failed := func(err error) restoreStep {
		log.Printf("deploy %s %s: restore revision %d: %v", deploy.ID, refOf(deploy.ID), previous.Revision, err)
		why := s.restoreWhy(deploy, previous, err, namespace)
		return restoreStep{outcome: &apphost.RollbackReport{Outcome: apphost.RollbackFailed,
			Detail: fmt.Sprintf("Revision %d could not be put back: %s", previous.Revision, why)}}
	}
	app, err := s.apps.Get(deploy.ProjectID, deploy.AppID)
	if err != nil || app == nil {
		log.Printf("deploy %s %s: read the app: %v", deploy.ID, refOf(deploy.ID), err)
		return failed(said("the app could not be read"))
	}
	restore, err := s.renderRestore(ctx, app, deploy, previous, replicas, namespace)
	if err != nil {
		return failed(err)
	}
	if err := s.runtime.RollBackAppWorkload(ctx, namespace, deploy.ID, restore); err != nil {
		return failed(err)
	}
	healthy := &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept,
		Detail: fmt.Sprintf("Revision %d kept serving. The new copies were removed.", previous.Revision)}
	if app.Disk != nil {
		healthy = &apphost.RollbackReport{Outcome: apphost.RollbackRestored,
			Detail: fmt.Sprintf("Revision %d was stopped to make room for this deploy, and is running again.", previous.Revision)}
	}
	return restoreStep{previous: previous, wait: true, outcome: healthy}
}

// stopFailedCopies is the rollback with nothing running to go back to: a first
// deploy, or one after which the app ran no copies. The failing copies are
// stopped, so they do not crash-loop on the customer's quota; the log is in the report.
func (s *AppDeployService) stopFailedCopies(ctx context.Context, deploy *apphost.Deploy, namespace string, previous *apphost.Deploy) *apphost.RollbackReport {
	if err := s.runtime.RollBackAppWorkload(ctx, namespace, deploy.ID, nil); err != nil {
		log.Printf("deploy %s %s: stop its copies: %v", deploy.ID, refOf(deploy.ID), err)
		return &apphost.RollbackReport{Outcome: apphost.RollbackFailed, Detail: "The new copies could not be stopped. Contact support " + refOf(deploy.ID) + "."}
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
	tierType, tier, err := s.appTier(ctx, app, 0)
	if err != nil {
		return nil, err
	}
	cfg.Tier, cfg.Replicas = tierType, min(replicas, tier.MaxReplicas)
	appName := failed.Spec.AppName
	if appName == "" {
		appName = app.Name
	}
	target := cfg.ToAppOf(app, appName)
	target.Disk = app.Disk
	render, err := s.baseRender(ctx, app.ProjectID)
	if err != nil {
		return nil, err
	}
	render.EnvRevision = strconv.Itoa(previous.Revision)
	render.DeployID = previous.ID
	render.DiskReadWriteOncePod = true
	render.ReusePinnedImages = cfg.ImagePull == apphost.ImagePullPublic
	render.FastSwitchProbes = true
	if render.PullAuth, err = s.pullAuth(app, cfg.Image); err != nil {
		return nil, err
	}
	declared, readDigest, err := s.imageVolumes(ctx, app.ProjectID, cfg.Image)
	if err != nil {
		return nil, err
	}
	render.ImageVolumes = declared.Volumes
	// A version that served comes back even where the authority cannot be read now.
	if render.DatabaseCA = databaseCAOptions(declared, readDigest); render.DatabaseCA != nil {
		render.DatabaseCA.Optional = true
	}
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
