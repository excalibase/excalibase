package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// SlotRuntime is what a runtime needs for an app to run its new version beside the serving one and switch
// traffic in one step (EXC-918). Kubernetes and a single host's Docker or Podman have it; a runtime without it
// deploys every app as a rolling update.
type SlotRuntime interface {
	AppSlotState(ctx context.Context, namespace string, app *apphost.App) (k8s.AppSlotState, error)
	AdoptBlueSlot(ctx context.Context, namespace string, app *apphost.App, timeout time.Duration) error
	ApplyAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload) error
	FlipAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload, to k8s.AppSlot, standbyUntil time.Time) error
	DiscardAppSlot(ctx context.Context, namespace, appName, appID string, slot k8s.AppSlot) error
	StopSlot(ctx context.Context, namespace, appName, appID string, slot k8s.AppSlot) error
	MarkStandby(ctx context.Context, namespace, appName, appID string, slot k8s.AppSlot, until time.Time) error
	StampUnmarkedStandbys(ctx context.Context, namespace string, now time.Time, window time.Duration) (int, error)
	RetireExpiredStandbys(ctx context.Context, namespace string, now time.Time) (int, error)
}

// preparedSlotGrace is how long past the deploy timeout a slot being prepared may live before the sweep
// stops it: a platform that died mid-deploy must not leave a whole second set of copies running.
const preparedSlotGrace = 5 * time.Minute

// sweepTicksWithTheFlagOff thins the standby sweep while no app can be switched: it still runs, so copies a
// switch left warm before the flag went off are stopped, but it does not list every namespace each minute.
const sweepTicksWithTheFlagOff = 10

// SetStandbyLimits sets the standby an app gets when it asks for none, and the most it may ask for.
func (s *AppDeployService) SetStandbyLimits(defaultMinutes, maxMinutes int) {
	s.standbyDefault, s.standbyMax = defaultMinutes, maxMinutes
}

func (s *AppDeployService) standbyWindow(asked int) time.Duration {
	def, limit := s.standbyDefault, s.standbyMax
	if def <= 0 {
		def = config.DefaultStandbyMinutes
	}
	if limit <= 0 {
		limit = config.DefaultStandbyMaxMinutes
	}
	return apphost.StandbyWindow(asked, def, limit)
}

// strategyPlan is how one deploy reaches traffic. slots is set when it runs in the idle slot and flips, or
// (stopLive) when it scales the slot that serves; otherwise it is a rolling update, with unavailable saying
// why when the app asked for more.
type strategyPlan struct {
	slots       SlotRuntime
	state       k8s.AppSlotState
	standby     time.Duration
	kind        string
	unavailable string
	// stopLive is a deploy of no copies for an app that serves from its second slot: that slot is scaled in place.
	stopLive bool
	// canary is set when the deploy runs as a canary (EXC-919): a few copies in the idle slot take a share.
	canary *canaryPlan
}

func (p strategyPlan) idle() k8s.AppSlot { return k8s.OtherSlot(p.state.Live) }

// twoSlots is true when the deploy runs a whole second set of copies beside the serving ones.
func (p strategyPlan) twoSlots() bool { return p.slots != nil && !p.stopLive }

// errGreenWithDisk is why an app that serves from its second slot cannot take a disk yet.
var errGreenWithDisk = errors.New("this app serves from its second slot, which cannot hold a disk: deploy it once without the disk " +
	"(with blue-green, or turn the strategy back to rolling) so it moves back to its first slot, then add the disk")

// planStrategy decides the deploy's strategy from the app's setting, the flag and what the cluster runs.
// An app that already serves from its green slot never rolls into blue (the Service still selects green):
// it deploys into the idle slot and flips with no warm copies, or, to stop it, scales green in place.
func (s *AppDeployService) planStrategy(ctx context.Context, deploy *apphost.Deploy, cfg apphost.DeployConfig, target *apphost.App, namespace string) (strategyPlan, error) {
	asked := cfg.DeployStrategy == apphost.StrategyBlueGreen || cfg.DeployStrategy == apphost.StrategyCanary
	slots, ok := s.runtime.(SlotRuntime)
	if !ok {
		plan := strategyPlan{kind: apphost.StrategyRolling}
		if asked {
			plan.unavailable = apphost.UnavailableRuntime
		}
		return plan, nil
	}
	state, err := s.slotStateWithoutCanary(ctx, slots, namespace, target)
	if err != nil {
		return strategyPlan{}, err
	}
	greenLive := state.Live == k8s.SlotGreen
	if greenLive && target.Disk != nil {
		return strategyPlan{}, errGreenWithDisk
	}
	reason := ""
	if asked {
		reason = s.whyNotBlueGreen(ctx, deploy, cfg, target, state)
	}
	plan := strategyPlan{slots: slots, state: state, kind: apphost.StrategyRolling, unavailable: reason}
	switch {
	case asked && reason == "":
		plan.kind, plan.standby = apphost.StrategyBlueGreen, s.standbyWindow(cfg.StandbyMinutes)
		plan.canary = s.planCanary(cfg)
		if plan.canary != nil {
			plan.kind = apphost.StrategyCanary
		}
	case greenLive && cfg.Replicas == 0:
		plan.stopLive = true
	case greenLive:
		// Slot-wise with no warm copies.
	default:
		plan.slots = nil
	}
	return plan, nil
}

// whyNotBlueGreen is the first reason this deploy cannot run in two slots, or "" when it can.
func (s *AppDeployService) whyNotBlueGreen(ctx context.Context, deploy *apphost.Deploy, cfg apphost.DeployConfig, target *apphost.App, state k8s.AppSlotState) string {
	if why := s.whyNotCanary(ctx, cfg); why != "" {
		return why
	}
	switch {
	case !features.Enabled(ctx, s.flags, features.AppBlueGreen):
		return apphost.UnavailableFlagOff
	case target.Disk != nil:
		return apphost.UnavailableDisk
	case cfg.Replicas == 0:
		return apphost.UnavailableStopped
	case len(state.Deploys) == 0:
		return apphost.UnavailableNoLiveVersion
	}
	previous, _ := s.previousDeploy(deploy)
	if previous == nil {
		return apphost.UnavailableNoLiveVersion
	}
	if !apphost.SameShape(previous.Config, cfg) {
		return apphost.UnavailableShapeDiffers
	}
	return ""
}

// recordStrategy tells the customer why a deploy that asked for a strategy rolled instead.
func (s *AppDeployService) recordStrategy(deploy *apphost.Deploy, plan strategyPlan) {
	if plan.unavailable == "" || plan.slots != nil {
		return
	}
	s.saveReport(deploy, &apphost.DeployReport{Strategy: &apphost.StrategyReport{Kind: apphost.StrategyRolling, Unavailable: plan.unavailable}})
}

// slotDeploy is one deploy that runs in the idle slot and flips: what it needs from apply, carried to the watch.
type slotDeploy struct {
	plan      strategyPlan
	app       *apphost.App
	target    *apphost.App
	workload  *k8s.AppWorkload
	render    k8s.AppRenderOptions
	namespace string
}

func (d slotDeploy) liveName() string {
	return k8s.AppSlotDeploymentName(d.target.Name, d.plan.state.Live)
}

func (d slotDeploy) idleName() string {
	return k8s.AppSlotDeploymentName(d.target.Name, d.plan.idle())
}

// startInSlots starts a deploy that goes through the slots: a stop in place, or a switch into the idle slot.
func (s *AppDeployService) startInSlots(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) (*apphost.Deploy, func(), error) {
	if run.plan.stopLive {
		return s.startLiveScale(ctx, deploy, run)
	}
	return s.startSlotDeploy(ctx, deploy, run)
}

// startSlotDeploy begins a deploy that runs the new version in the idle slot. Nothing reaches the cluster
// until the watch runs; the serving slot is never written.
func (s *AppDeployService) startSlotDeploy(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) (*apphost.Deploy, func(), error) {
	inSlot, err := run.workload.IntoSlot(run.plan.idle())
	if err != nil {
		s.fail(ctx, deploy, err, run.namespace, run.liveName())
		return deploy, nil, nil
	}
	run.workload = inSlot
	if run.plan.canary != nil {
		run.workload.Deployment.Spec.Replicas = &run.plan.canary.copies
	}
	s.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{
		Kind: run.plan.kind, Phase: apphost.PhasePreparing, Unavailable: run.plan.unavailable}})
	steps := rolloutSteps{
		waitName: run.idleName(), appName: run.target.Name,
		finish: func(ctx context.Context, d *apphost.Deploy) { s.slotReady(ctx, d, run) },
		fail:   func(ctx context.Context, d *apphost.Deploy, cause error) { s.abortSlot(ctx, d, run, cause) },
	}
	if len(deploy.Config.PreDeployCommand) > 0 {
		hooks := switchHooks{
			prepare: func(ctx context.Context) error { return s.adoptServingSlot(ctx, deploy, run) },
			commit:  func(ctx context.Context) error { return s.applyIdleSlot(ctx, deploy, run) },
		}
		return s.startWithPreDeploy(ctx, deploy, preDeployTarget{app: run.target, render: run.render}, hooks, run.namespace, run.liveName(), &steps)
	}
	steps.before = func(ctx context.Context, d *apphost.Deploy) bool { return s.prepareSlot(ctx, d, run) }
	watched := *deploy
	return deploy, func() { s.watchWith(ctx, watched, run.namespace, steps) }, nil
}

// startLiveScale deploys no copies to an app that serves from its second slot: that slot is scaled in
// place, since a slot with no copies cannot take traffic.
func (s *AppDeployService) startLiveScale(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) (*apphost.Deploy, func(), error) {
	inLive, err := run.workload.IntoSlot(run.plan.state.Live)
	if err != nil {
		s.fail(ctx, deploy, err, run.namespace, run.liveName())
		return deploy, nil, nil
	}
	if err := s.commitWorkload(ctx, run.app, run.target, inLive, run.render, run.namespace); err != nil {
		s.fail(ctx, deploy, err, run.namespace, run.liveName())
		return deploy, nil, nil
	}
	s.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	watched := *deploy
	return deploy, func() {
		s.watchWith(ctx, watched, run.namespace, rolloutSteps{waitName: run.liveName(), appName: run.target.Name,
			fail: func(ctx context.Context, d *apphost.Deploy, cause error) {
				s.fail(ctx, d, cause, run.namespace, run.liveName())
			}})
	}, nil
}

// adoptServingSlot makes the serving copy ready for a switch when it predates slots.
func (s *AppDeployService) adoptServingSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	if run.plan.state.Live != k8s.SlotBlue {
		return nil
	}
	if err := run.plan.slots.AdoptBlueSlot(ctx, run.namespace, run.target, deploy.Config.DeployTimeout(s.timeout)); err != nil {
		return fmt.Errorf("make the serving copy ready for a switch: %w", err)
	}
	return nil
}

// prepareSlot adopts the serving copy, then applies the new version into the idle slot under the app's lease.
// It answers false once the deploy has ended.
func (s *AppDeployService) prepareSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) bool {
	if err := s.adoptServingSlot(ctx, deploy, run); err != nil {
		s.abortSlot(ctx, deploy, run, err)
		return false
	}
	proceed, err := s.applyUnderLease(ctx, deploy, run)
	if err != nil {
		s.abortSlot(ctx, deploy, run, err)
		return false
	}
	return proceed
}

// applyUnderLease writes the new version into the idle slot while holding the app's lease, which it lets go
// before returning so a failure can be cleaned up under a lease of its own. It answers false with no error
// once the deploy has ended.
func (s *AppDeployService) applyUnderLease(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) (bool, error) {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		return false, fmt.Errorf("the app was busy when the new version was ready to start: %w", err)
	}
	defer release()
	if !s.stillCurrent(deploy) {
		return false, nil
	}
	if err := s.checkStart(ctx, deploy.ProjectID); err != nil {
		return false, err
	}
	return true, s.applyIdleSlot(ctx, deploy, run)
}

// applyIdleSlot writes the new version beside the serving one and does the work every apply does around it.
// The slot gets a stop time at once, so a platform that dies before the flip leaves nothing running for ever.
// It removes the slot again when any step fails: the caller holds the app's lease.
func (s *AppDeployService) applyIdleSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	if err := s.startIdleSlot(ctx, deploy, run); err != nil {
		s.closeCanaryOf(ctx, run)
		if discardErr := run.plan.slots.DiscardAppSlot(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.idle()); discardErr != nil {
			log.Printf("deploy %s: remove its new copies: %v", deploy.ID, discardErr)
		}
		return err
	}
	s.retireEarlierStandbyReport(deploy, run)
	s.closeSurge(ctx, deploy.ProjectID, deploy.AppID)
	return nil
}

func (s *AppDeployService) startIdleSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	if err := s.beginCanaryOf(ctx, run); err != nil {
		return err
	}
	if err := run.plan.slots.ApplyAppSlot(ctx, run.namespace, run.workload); err != nil {
		return fmt.Errorf("start the new version beside the serving one: %w", err)
	}
	if err := s.limitPreparedSlot(ctx, deploy, run); err != nil {
		return err
	}
	if err := s.confirmPullAuth(ctx, run.app.ProjectID, run.namespace, run.render.PullAuth); err != nil {
		return err
	}
	if s.domainSync != nil {
		if err := s.domainSync(ctx, run.namespace, run.target); err != nil {
			return fmt.Errorf(errRouteDomains, err)
		}
	}
	s.clearSuspension(run.app.ProjectID, run.app.ID)
	return nil
}

// retireEarlierStandbyReport says on the deploy that is serving now, and kept its predecessor warm in the
// slot just overwritten, that the standby is gone, so its report does not promise one that no longer exists.
func (s *AppDeployService) retireEarlierStandbyReport(deploy *apphost.Deploy, run slotDeploy) {
	earlierID := run.plan.state.Deploys[run.plan.state.Live]
	if earlierID == "" || earlierID == deploy.ID {
		return
	}
	earlier, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, earlierID)
	if err != nil || earlier == nil || earlier.Spec.Report == nil || earlier.Spec.Report.Strategy == nil ||
		earlier.Spec.Report.Strategy.Phase != apphost.PhaseStandby {
		return
	}
	report := *earlier.Spec.Report
	strategy := *report.Strategy
	strategy.Phase = apphost.PhaseRetired
	report.Strategy = &strategy
	if err := s.deploys.UpdateReport(earlier.ID, &report); err != nil {
		log.Printf("deploy %s: mark its report retired: %v", earlier.ID, err)
	}
}

// stillCurrent is true while the deploy is the unfinished one: a newer deploy, a pause or a deletion ended it.
func (s *AppDeployService) stillCurrent(deploy *apphost.Deploy) bool {
	current, err := s.deploys.Get(deploy.ProjectID, deploy.AppID, deploy.ID)
	if err != nil {
		log.Printf("deploy %s: read it back: %v", deploy.ID, err)
		return false
	}
	return current != nil && isUnfinished(current.Status)
}

// flipSlot moves all traffic to the new copies in one step, once they are all ready, and marks the old ones warm.
func (s *AppDeployService) flipSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) {
	until, proceed, err := s.flipUnderLease(ctx, deploy, run)
	if errors.Is(err, k8s.ErrTrafficMovedRouteNotWritten) {
		s.failStaleRoute(ctx, deploy, run, err)
		return
	}
	if err != nil {
		s.abortSlot(ctx, deploy, run, err)
		return
	}
	if !proceed {
		return
	}
	report := apphost.StrategyReport{Kind: run.plan.kind, Phase: apphost.PhaseSwitched, Unavailable: run.plan.unavailable}
	if run.plan.standby > 0 {
		report.Phase, report.StandbyUntil = apphost.PhaseStandby, &until
		report.StandbyDeployID = run.plan.state.Deploys[run.plan.state.Live]
	}
	s.saveReport(deploy, &apphost.DeployReport{Strategy: &report})
	s.finish(deploy, apphost.DeployStatusSucceeded, "", apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true))
}

// failStaleRoute ends a deploy whose traffic moved but whose route could not be written. The new copies
// serve, so nothing is discarded and the report does not say the previous version kept serving; the old
// copies carry a stop time. The route is written again by the next deploy.
func (s *AppDeployService) failStaleRoute(ctx context.Context, deploy *apphost.Deploy, run slotDeploy, cause error) {
	log.Printf("deploy %s: %v", deploy.ID, cause)
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout,
		Strategy: &apphost.StrategyReport{Kind: run.plan.kind, Phase: apphost.PhaseSwitched, Unavailable: run.plan.unavailable}})
	s.fail(ctx, deploy, errors.New("traffic moved to the new version but its route (Ingress or certificate) could not be written, "+
		"so the public address may still use the old version's settings: deploy again to write it"), run.namespace, run.idleName())
}

// flipUnderLease switches the Service while holding the app's lease, and lets it go before returning.
func (s *AppDeployService) flipUnderLease(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) (time.Time, bool, error) {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("the app was busy when the new version was ready to switch: %w", err)
	}
	defer release()
	if !s.stillCurrent(deploy) {
		return time.Time{}, false, nil
	}
	if err := s.checkStart(ctx, deploy.ProjectID); err != nil {
		return time.Time{}, false, err
	}
	until := time.Now().UTC().Add(run.plan.standby)
	err = s.flipOnce(ctx, run, until)
	if err != nil {
		if errors.Is(err, k8s.ErrTrafficMovedRouteNotWritten) {
			s.recordWarmCopies(ctx, deploy, run, until)
			return time.Time{}, false, err
		}
		if !s.flipLanded(ctx, deploy, run) {
			return time.Time{}, false, fmt.Errorf("switch traffic to the new version: %w", err)
		}
		log.Printf("deploy %s: traffic moved but the old copies' stop time was not written: %v", deploy.ID, err)
		s.markOldSlot(ctx, run, until)
	}
	s.recordWarmCopies(ctx, deploy, run, until)
	s.stopOldSlotWhenNothingIsKept(ctx, deploy, run)
	if err := s.runtime.PruneAppWorkload(ctx, run.namespace, deploy.AppID, run.target.Name, s.stopTimeout); err != nil {
		log.Printf("deploy %s: remove what the app ran under an earlier name: %v", deploy.ID, err)
	}
	return until, true, nil
}

// recordWarmCopies records the window of the old copies kept warm after traffic moved. It runs while the app's lease is
// held, so the next deploy cannot close the window before it is written.
func (s *AppDeployService) recordWarmCopies(ctx context.Context, deploy *apphost.Deploy, run slotDeploy, until time.Time) {
	if run.plan.standby > 0 {
		s.openSurge(ctx, deploy, run.plan.state.Deploys[run.plan.state.Live], until.Add(-run.plan.standby), until)
	}
}

// flipOnce switches the Service and, when only the route failed after traffic moved, writes it once more:
// the flip is safe to repeat, since the target is ready and now the one that serves.
func (s *AppDeployService) flipOnce(ctx context.Context, run slotDeploy, until time.Time) error {
	err := run.plan.slots.FlipAppSlot(ctx, run.namespace, run.workload, run.plan.idle(), until)
	if errors.Is(err, k8s.ErrTrafficMovedRouteNotWritten) {
		log.Printf("app %s: traffic moved but the route was not written, writing it again: %v", run.target.Name, err)
		retryErr := run.plan.slots.FlipAppSlot(ctx, run.namespace, run.workload, run.plan.idle(), until)
		if retryErr != nil && !errors.Is(retryErr, k8s.ErrTrafficMovedRouteNotWritten) {
			// Traffic moved on the first call, so a retry that fails earlier still leaves the stale route.
			return errors.Join(err, retryErr)
		}
		return retryErr
	}
	return err
}

// stopOldSlotWhenNothingIsKept stops the old copies at once when the deploy asked for no standby; the stop
// time the flip wrote (now) is the backstop if this call fails.
func (s *AppDeployService) stopOldSlotWhenNothingIsKept(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) {
	if run.plan.standby > 0 {
		return
	}
	if err := run.plan.slots.StopSlot(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.state.Live); err != nil {
		log.Printf("deploy %s: stop the old copies, the standby sweep will: %v", deploy.ID, err)
	}
}

// flipLanded is true when the cluster says the new version serves: a flip that failed after moving the
// Service is a switch that happened, whatever it answered.
func (s *AppDeployService) flipLanded(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) bool {
	state, err := run.plan.slots.AppSlotState(ctx, run.namespace, run.target)
	return err == nil && state.Live == run.plan.idle() && state.Deploys[state.Live] == deploy.ID
}

// markOldSlot gives the slot that stopped serving its stop time; when that fails too, the standby sweep
// stamps it, so the copies are never left for ever.
func (s *AppDeployService) markOldSlot(ctx context.Context, run slotDeploy, until time.Time) {
	if err := run.plan.slots.MarkStandby(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.state.Live, until); err != nil {
		log.Printf("app %s: the old copies have no stop time yet, the standby sweep will give them one: %v", run.target.Name, err)
	}
}

// abortSlot ends a slot deploy that did not become the serving version: it reads why from the new copies,
// removes them, and fails the deploy. The serving slot is never touched, so it never stopped serving.
func (s *AppDeployService) abortSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy, cause error) {
	if fenced(ctx) || ctx.Err() != nil {
		return
	}
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		log.Printf("deploy %s: the app was busy, so its new copies were not removed: %v", deploy.ID, err)
		s.fail(ctx, deploy, cause, run.namespace, run.liveName())
		return
	}
	defer release()
	if !s.stillCurrent(deploy) {
		return
	}
	report := apphost.DeployReport{Stage: apphost.StageRollout,
		Strategy: &apphost.StrategyReport{Kind: run.plan.kind, Phase: apphost.PhaseAborted, Unavailable: run.plan.unavailable},
		Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept, Detail: "The new version never served; the previous version kept serving."}}
	report.LogTail = s.failureLog(ctx, deploy, run.namespace, run.idleName())
	s.closeCanaryOf(ctx, run)
	if err := run.plan.slots.DiscardAppSlot(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.idle()); err != nil {
		log.Printf("deploy %s: remove its new copies: %v", deploy.ID, err)
		report.Rollback.Detail = "The previous version kept serving. The new copies could not be removed; they stop at their time limit."
	}
	s.saveReport(deploy, &report)
	s.fail(ctx, deploy, cause, run.namespace, run.liveName())
}

// resumeSlotDeploy settles a slot deploy found unfinished after a restart. The new version either already
// serves, which is finished, or it never flipped, which is discarded: the rendered workload is not kept,
// so the flip cannot be redone. It answers true when the deploy is a slot deploy.
func (s *AppDeployService) resumeSlotDeploy(ctx context.Context, deploy *apphost.Deploy, app *apphost.App, namespace string) bool {
	report := deploy.Spec.Report
	slots, ok := s.runtime.(SlotRuntime)
	if report == nil || report.Strategy == nil || report.Strategy.Phase != apphost.PhasePreparing || !ok {
		return false
	}
	s.watchWith(ctx, *deploy, namespace, rolloutSteps{waitName: k8s.AppObjectName(app.Name), appName: app.Name,
		before: func(ctx context.Context, d *apphost.Deploy) bool {
			s.settleSlotDeploy(ctx, d, slots, app, namespace)
			return false
		}})
	return true
}

// settleSlotDeploy decides, under the app's lease and only while the deploy is still the current one, whether
// the new version serves (finish it and stamp the old slot's stop time, which the restart may have lost) or
// never flipped (discard the idle slot, if it is this deploy's, and fail).
func (s *AppDeployService) settleSlotDeploy(ctx context.Context, deploy *apphost.Deploy, slots SlotRuntime, app *apphost.App, namespace string) {
	release, err := s.holdAppForDeploy(ctx, deploy.ProjectID, deploy.AppID)
	if err != nil {
		log.Printf("resume deploy %s: the app is busy, so it is left for the next sweep: %v", deploy.ID, err)
		return
	}
	defer release()
	if !s.stillCurrent(deploy) {
		return
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		log.Printf("resume deploy %s: read the app's slots: %v", deploy.ID, err)
		return
	}
	kind := deploy.Spec.Report.Strategy.Kind
	if state.Deploys[state.Live] == deploy.ID {
		s.stampOldSlotAfterRestart(ctx, deploy, slots, app, namespace, state)
		s.saveReport(deploy, &apphost.DeployReport{Strategy: &apphost.StrategyReport{Kind: kind, Phase: apphost.PhaseSwitched}})
		s.finish(deploy, apphost.DeployStatusSucceeded, "", apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true))
		return
	}
	idle := k8s.OtherSlot(state.Live)
	if state.Deploys[idle] == deploy.ID {
		if canaries, ok := slots.(CanaryRuntime); ok && state.Canary == idle {
			if err := canaries.CloseCanary(ctx, namespace, app.Name, app.ID); err != nil {
				log.Printf("resume deploy %s: stop sending its canary traffic: %v", deploy.ID, err)
			}
		}
		if err := slots.DiscardAppSlot(ctx, namespace, app.Name, app.ID, idle); err != nil {
			log.Printf("resume deploy %s: remove its new copies: %v", deploy.ID, err)
		}
	}
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout,
		Strategy: &apphost.StrategyReport{Kind: kind, Phase: apphost.PhaseAborted},
		Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept, Detail: "The platform restarted before the new version was switched in; the previous version kept serving. Deploy again."}})
	s.fail(ctx, deploy, errors.New("the platform restarted before the new version was switched in"), namespace, k8s.AppSlotDeploymentName(app.Name, state.Live))
}

// stampOldSlotAfterRestart gives the slot that stopped serving the time to stop that the restart may have
// lost between the traffic move and its write.
func (s *AppDeployService) stampOldSlotAfterRestart(ctx context.Context, deploy *apphost.Deploy, slots SlotRuntime, app *apphost.App, namespace string, state k8s.AppSlotState) {
	s.stampOldSlotAs(ctx, deploy.ID, deploy, slots, app, namespace, state)
}

// stampOldSlotAs is stampOldSlotAfterRestart with the copies' window recorded under key.
func (s *AppDeployService) stampOldSlotAs(ctx context.Context, key string, deploy *apphost.Deploy, slots SlotRuntime, app *apphost.App, namespace string, state k8s.AppSlotState) {
	old := k8s.OtherSlot(state.Live)
	if _, exists := state.Deploys[old]; !exists {
		return
	}
	now := time.Now().UTC()
	until := now.Add(s.standbyWindow(deploy.Config.StandbyMinutes))
	if err := slots.MarkStandby(ctx, namespace, app.Name, app.ID, old, until); err != nil {
		log.Printf("resume deploy %s: the old copies have no stop time yet, the standby sweep will give them one: %v", deploy.ID, err)
	}
	s.openSurgeAs(ctx, key, deploy, state.Deploys[old], now, until)
}

// RetireExpiredStandbys stops the old copies of every project whose standby time has passed, and returns how
// many it stopped. Copies that run with no stop time at all (a switch that moved traffic and was lost before
// writing one) are first given the default standby, never stopped at once: a slot being prepared looks the
// same and carries its own time. It reads the cluster, so a restart or another replica loses nothing.
func (s *AppDeployService) RetireExpiredStandbys(ctx context.Context, now time.Time) int {
	slots, ok := s.runtime.(SlotRuntime)
	if !ok || s.instances == nil {
		return 0
	}
	instances, err := s.instances.FindAll()
	if err != nil {
		log.Printf("standby sweep: list projects: %v", err)
		return 0
	}
	retired := 0
	seen := map[string]bool{}
	for _, inst := range instances {
		if inst.Namespace == "" || seen[inst.Namespace] || ctx.Err() != nil {
			continue
		}
		seen[inst.Namespace] = true
		if _, err := slots.StampUnmarkedStandbys(ctx, inst.Namespace, now, s.standbyWindow(0)); err != nil {
			log.Printf("standby sweep: stamp %s: %v", inst.Namespace, err)
		}
		stopped, err := slots.RetireExpiredStandbys(ctx, inst.Namespace, now)
		if err != nil {
			log.Printf("standby sweep: %s: %v", inst.Namespace, err)
		}
		retired += stopped
	}
	return retired
}

// sweepStandbys is the sweeper's standby step. With the flag off it runs on every tenth tick only. Canaries are
// swept first and on every tick, flag or not: a canary must end at its hold even after the flag went off.
func (s *AppDeployService) sweepStandbys(ctx context.Context) {
	s.SweepCanaries(ctx, time.Now())
	tick := s.sweepTicks.Add(1)
	if !features.Enabled(ctx, s.flags, features.AppBlueGreen) && tick%sweepTicksWithTheFlagOff != 0 {
		return
	}
	s.RetireExpiredStandbys(ctx, time.Now())
}

var (
	_ SlotRuntime   = (*k8s.Client)(nil)
	_ SlotRuntime   = (*k8s.MockClient)(nil)
	_ SlotRuntime   = (*dockerapps.Runtime)(nil)
	_ CanaryRuntime = (*k8s.Client)(nil)
	_ CanaryRuntime = (*k8s.MockClient)(nil)
	_ CanaryRuntime = (*dockerapps.Runtime)(nil)
)
