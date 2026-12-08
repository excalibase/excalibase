package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// CanaryRuntime is what a runtime needs to run a canary (EXC-919): the idle slot takes a share of the traffic
// beside the live one, recorded where a restart or another replica reads it, until a promote or an abort.
type CanaryRuntime interface {
	BeginCanary(ctx context.Context, namespace, appName, appID string, slot k8s.AppSlot) error
	OpenCanary(ctx context.Context, namespace, appName, appID, deployID string, slot k8s.AppSlot, until time.Time) error
	CloseCanary(ctx context.Context, namespace, appName, appID string) error
	ScaleCanary(ctx context.Context, namespace, appName, appID string, scale k8s.CanaryScale) error
	Canaries(ctx context.Context, namespace string, now time.Time) ([]k8s.CanaryInfo, error)
}

// Why a promote or an abort is refused.
var (
	// ErrCanaryOff: promoting is not available while canary deploys are off; the route does not exist.
	ErrCanaryOff = errors.New("canary deploys are not available")
	// ErrCanaryNotRunning: the deploy named is not the canary that takes a share of the app's traffic now.
	ErrCanaryNotRunning = errors.New("that deploy is not the app's running canary")
)

var errNoCanaryRuntime = errors.New("this runtime runs no canary")

// Messages used in more than one place.
const (
	msgReadSlotState = "read which copy of the app serves: %w"
	msgAppVersionAt  = "%w: it is at version %d, not %d"
	msgSweepApp      = "canary sweep: app %s: %v"
)

// canaryPlan is how a canary deploy runs: its copies, the share they take, and how long it may run.
type canaryPlan struct {
	copies  int32
	percent int
	hold    time.Duration
}

// whyNotCanary is why a deploy that asks for a canary cannot run as one, "" when it can or asks for none.
func (s *AppDeployService) whyNotCanary(ctx context.Context, cfg apphost.DeployConfig) string {
	if cfg.DeployStrategy != apphost.StrategyCanary {
		return ""
	}
	if !features.Enabled(ctx, s.flags, features.AppCanary) {
		return apphost.UnavailableFlagOff
	}
	if features.Enabled(ctx, s.flags, features.CreditBurn) && !s.surgeOn(ctx) {
		// Asked on every deploy, not only when the flags are read: no canary whose copies cannot be billed.
		return apphost.UnavailableCanaryUnbilled
	}
	if _, ok := s.runtime.(CanaryRuntime); !ok {
		return apphost.UnavailableRuntime
	}
	if cfg.Replicas == 0 {
		return apphost.UnavailableStopped
	}
	if _, _, err := apphost.ChooseCanaryCopies(cfg.Replicas, cfg.CanaryPercent); err != nil {
		return apphost.UnavailableCanaryPercent
	}
	return ""
}

// planCanary is the canary a deploy runs, nil for one that asks for none. whyNotCanary has checked it can.
func (s *AppDeployService) planCanary(cfg apphost.DeployConfig) *canaryPlan {
	if cfg.DeployStrategy != apphost.StrategyCanary {
		return nil
	}
	copies, percent, err := apphost.ChooseCanaryCopies(cfg.Replicas, cfg.CanaryPercent)
	if err != nil {
		return nil
	}
	return &canaryPlan{copies: int32(copies), percent: percent, hold: time.Duration(apphost.CanaryHold(cfg.CanaryHoldMinutes)) * time.Minute}
}

// slotStateWithoutCanary reads the app's slots and ends a canary that still runs: every deploy replaces it, the
// newest wins. The caller holds the app's lease. A canary that cannot be ended fails the deploy, so the new
// version never overwrites copies that still take traffic.
func (s *AppDeployService) slotStateWithoutCanary(ctx context.Context, slots SlotRuntime, namespace string, app *apphost.App) (k8s.AppSlotState, error) {
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		return state, fmt.Errorf(msgReadSlotState, err)
	}
	run := app
	if len(state.Deploys) == 0 {
		// Nothing runs under this name: a renamed app may still run its canary under the old one.
		if run, err = s.asRun(ctx, namespace, app); err != nil {
			return state, err
		}
		if run != app {
			if state, err = slots.AppSlotState(ctx, namespace, run); err != nil {
				return state, fmt.Errorf(msgReadSlotState, err)
			}
		}
	}
	if state.Canary == "" {
		return state, nil
	}
	canaryID := state.Deploys[state.Canary]
	if err := s.refuseServing(app, canaryID); err != nil {
		return state, err
	}
	if err := s.removeCanary(ctx, namespace, run, state.Canary); err != nil {
		return state, fmt.Errorf("end the canary this deploy replaces: %w", err)
	}
	if canaryID != "" {
		s.reportCanaryEnd(app, canaryID, apphost.CanaryAbortNewDeploy)
	}
	return slots.AppSlotState(ctx, namespace, app)
}

// removeCanary stops sending the canary traffic, then removes its copies: no request is routed to a copy that
// is going away. A route that cannot be closed removes nothing.
func (s *AppDeployService) removeCanary(ctx context.Context, namespace string, app *apphost.App, slot k8s.AppSlot) error {
	canaries, ok := s.runtime.(CanaryRuntime)
	slots, slotted := s.runtime.(SlotRuntime)
	if !ok || !slotted {
		return errNoCanaryRuntime
	}
	if err := canaries.CloseCanary(ctx, namespace, app.Name, app.ID); err != nil {
		return fmt.Errorf("stop sending the canary traffic: %w", err)
	}
	s.closeSurge(ctx, app.ProjectID, app.ID)
	if err := slots.DiscardAppSlot(ctx, namespace, app.Name, app.ID, slot); err != nil {
		// The copies get no traffic now; the standby sweep stamps and stops copies that run unrouted.
		log.Printf("app %s: remove the canary's copies, the standby sweep will: %v", app.ID, err)
	}
	return nil
}

// reportCanaryEnd says on the canary's report why it ended. Its status was already set by whoever ended it.
func (s *AppDeployService) reportCanaryEnd(app *apphost.App, deployID, reason string) {
	deploy, err := s.deploys.Get(app.ProjectID, app.ID, deployID)
	if err != nil || deploy == nil {
		return
	}
	strategy := apphost.StrategyReport{Kind: apphost.StrategyCanary}
	if deploy.Spec.Report != nil && deploy.Spec.Report.Strategy != nil {
		strategy = *deploy.Spec.Report.Strategy
	}
	strategy.Phase, strategy.AbortReason = apphost.PhaseAborted, reason
	report := reportWithStrategy(deploy, strategy)
	report.Rollback = &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept, Detail: "The canary ended without a promote; the previous version kept serving."}
	if err := s.deploys.UpdateReport(deploy.ID, report); err != nil {
		log.Printf("deploy %s: report why its canary ended: %v", deploy.ID, err)
	}
}

// beginCanaryOf records the idle slot as a starting canary before its copies are written, so no sweep takes it
// for a standby; a slot deploy that is no canary does nothing here.
func (s *AppDeployService) beginCanaryOf(ctx context.Context, run slotDeploy) error {
	if run.plan.canary == nil {
		return nil
	}
	canaries, ok := run.plan.slots.(CanaryRuntime)
	if !ok {
		return errNoCanaryRuntime
	}
	if err := canaries.BeginCanary(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.idle()); err != nil {
		return fmt.Errorf("record the canary: %w", err)
	}
	return nil
}

// limitPreparedSlot gives the slot being prepared a stop time, so a platform that dies before the flip leaves
// nothing running for ever. A canary carries its start time on the record instead, which the canary sweep reads.
func (s *AppDeployService) limitPreparedSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	if run.plan.canary != nil {
		return nil
	}
	limit := time.Now().UTC().Add(deploy.Config.DeployTimeout(s.timeout) + preparedSlotGrace)
	if err := run.plan.slots.MarkStandby(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.idle(), limit); err != nil {
		return fmt.Errorf("give the new copies a time to stop if the deploy is lost: %w", err)
	}
	return nil
}

// closeCanaryOf stops sending a canary that never got going any traffic, before its copies are discarded.
func (s *AppDeployService) closeCanaryOf(ctx context.Context, run slotDeploy) {
	if run.plan.canary == nil {
		return
	}
	if canaries, ok := run.plan.slots.(CanaryRuntime); ok {
		if err := canaries.CloseCanary(ctx, run.namespace, run.target.Name, run.app.ID); err != nil {
			log.Printf("app %s: forget the canary that never started: %v", run.app.ID, err)
		}
	}
}

// slotReady is what a slot deploy does once its copies are ready: a canary starts taking its share, anything
// else flips.
func (s *AppDeployService) slotReady(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) {
	if run.plan.canary == nil {
		s.flipSlot(ctx, deploy, run)
		return
	}
	if err := s.openUnderLease(ctx, deploy, run); err != nil {
		s.abortSlot(ctx, deploy, run, err)
	}
}

// openUnderLease sends the canary its share and records the deploy as a canary, both under the app's lease, so a
// sweep never sees a live canary whose deploy still reads rolling. A status that cannot be written takes the
// traffic away again: the cluster never runs a canary the store does not know of.
func (s *AppDeployService) openUnderLease(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		return fmt.Errorf("the app was busy when the canary was ready to take traffic: %w", err)
	}
	defer release()
	if !s.stillCurrent(deploy) || s.fencedOut(deploy) {
		return nil
	}
	if err := s.checkStart(ctx, deploy.ProjectID); err != nil {
		return err
	}
	canaries, ok := run.plan.slots.(CanaryRuntime)
	if !ok {
		return errNoCanaryRuntime
	}
	until := time.Now().UTC().Add(run.plan.canary.hold).Truncate(time.Second)
	if err := canaries.OpenCanary(ctx, run.namespace, run.target.Name, run.app.ID, deploy.ID, run.plan.idle(), until); err != nil {
		return fmt.Errorf("send the canary its share of the traffic: %w", err)
	}
	if err := s.deploys.UpdateStatus(deploy.ID, apphost.DeployStatusCanary, "", nil); err != nil {
		return fmt.Errorf("record the canary, so its traffic was taken away again: %w", err)
	}
	deploy.Status, deploy.FailureReason, deploy.FinishedAt = apphost.DeployStatusCanary, "", nil
	s.saveReport(deploy, &apphost.DeployReport{Strategy: &apphost.StrategyReport{Kind: apphost.StrategyCanary, Phase: apphost.PhaseCanary,
		CanaryPercent: run.plan.canary.percent, CanaryCopies: int(run.plan.canary.copies), CanaryUntil: &until}})
	s.billCanary(ctx, deploy, int(run.plan.canary.copies), until)
	return nil
}

// AbortCanary sends all the app's traffic back to the version that serves and removes the canary's copies. It is
// never behind the flag or the org guard: a running canary can always be stopped. An abort of a canary that
// already ended aborted answers it again.
func (s *AppDeployService) AbortCanary(ctx context.Context, projectID, appID, deployID string) (*apphost.Deploy, error) {
	release, err := s.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	defer release()
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	deploy, err := s.deployByID(app, deployID)
	if err != nil {
		return nil, err
	}
	if deploy.Status == apphost.DeployStatusAborted {
		return deploy, nil
	}
	if deploy.Status != apphost.DeployStatusCanary {
		return nil, ErrCanaryNotRunning
	}
	if err := s.abortCanaryHeld(context.WithoutCancel(ctx), app, deploy, apphost.CanaryAbortAsked); err != nil {
		return nil, err
	}
	return s.deployByID(app, deployID)
}

// abortCanaryHeld ends a live canary: the route first, then the copies, then the record. The caller holds the
// app's lease. A canary the cluster no longer runs is only recorded.
func (s *AppDeployService) abortCanaryHeld(ctx context.Context, app *apphost.App, deploy *apphost.Deploy, reason string) error {
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		return err
	}
	slots, ok := s.runtime.(SlotRuntime)
	if !ok {
		return errNoCanaryRuntime
	}
	run, err := s.asRun(ctx, namespace, app)
	if err != nil {
		return err
	}
	state, err := slots.AppSlotState(ctx, namespace, run)
	if err != nil {
		return fmt.Errorf(msgReadSlotState, err)
	}
	if state.NoService {
		return errCanaryNoService
	}
	if state.Live != "" && state.Deploys[state.Live] == deploy.ID {
		// A promote moved traffic but its record failed: this version serves, so aborting it would undo the promote.
		return errCanaryServes
	}
	if state.Canary != "" && state.Deploys[state.Canary] == deploy.ID {
		if err := s.removeCanary(ctx, namespace, run, state.Canary); err != nil {
			return err
		}
	}
	if _, err := s.deploys.FinishCanary(deploy.ID, apphost.DeployStatusAborted, "", time.Now().UTC(), ""); err != nil {
		return fmt.Errorf("record the aborted canary: %w", err)
	}
	s.closeSurge(ctx, app.ProjectID, app.ID)
	s.reportCanaryEnd(app, deploy.ID, reason)
	s.restoreServingImage(app, deploy)
	return nil
}

// restoreServingImage puts the app back on the image that serves when the aborted canary's image deploy moved it,
// so a later plain deploy does not bring the canary's version back. An app edited since is left as it is.
func (s *AppDeployService) restoreServingImage(app *apphost.App, aborted *apphost.Deploy) {
	current, err := s.lookupApp(app.ProjectID, app.ID)
	if err != nil || aborted.Digest == "" || current.ResolvedDigest != aborted.Digest || current.Image != aborted.ImageRef {
		return
	}
	serving, err := s.deploys.GetLastSucceeded(app.ProjectID, app.ID)
	if err != nil || serving == nil {
		log.Printf("app %s: find the image that serves after the canary's abort: %v", app.ID, err)
		return
	}
	image, digest := serving.Image, serving.Digest
	if serving.Digest != "" {
		image = serving.ImageRef
	}
	s.recordDeployedImage(app.ProjectID, app.ID, image, digest)
}

// abortCanaryForStop ends the app's canary before a pause, suspension or credit stop, so resuming never brings it
// back and its copies are never billed while stopped. The caller holds the app's lease. A failure is logged: the
// stop scales every slot to nothing anyway, and the canary sweep ends what is left.
func (s *AppDeployService) abortCanaryForStop(ctx context.Context, app *apphost.App) {
	latest, err := s.deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil || latest == nil || latest.Status != apphost.DeployStatusCanary {
		return
	}
	if err := s.endCanaryRecord(ctx, app, latest, apphost.CanaryAbortStopped); err != nil {
		log.Printf("app %s: end its canary before stopping it: %v", app.ID, err)
	}
}
