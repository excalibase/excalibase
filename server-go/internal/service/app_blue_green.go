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

// SlotRuntime is what a runtime needs for an app to run its new version beside the serving one and switch
// traffic in one step (EXC-918). Kubernetes has it; a single host does not yet, and a runtime without it
// deploys every app as a rolling update.
type SlotRuntime interface {
	AppSlotState(ctx context.Context, namespace string, app *apphost.App) (k8s.AppSlotState, error)
	AdoptBlueSlot(ctx context.Context, namespace string, app *apphost.App, timeout time.Duration) error
	ApplyAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload) error
	FlipAppSlot(ctx context.Context, namespace string, workload *k8s.AppWorkload, to k8s.AppSlot, standbyUntil time.Time) error
	DiscardAppSlot(ctx context.Context, namespace, appName, appID string, slot k8s.AppSlot) error
	RetireExpiredStandbys(ctx context.Context, namespace string, now time.Time) (int, error)
}

const (
	// DefaultStandbyMinutes is how long the old copies stay warm when the app and the install say nothing.
	DefaultStandbyMinutes = 15
	// DefaultStandbyMaxMinutes bounds what an app may ask for, since the warm copies are billed.
	DefaultStandbyMaxMinutes = 60
)

// SetStandbyLimits sets the standby an app gets when it asks for none, and the most it may ask for.
func (s *AppDeployService) SetStandbyLimits(defaultMinutes, maxMinutes int) {
	s.standbyDefault, s.standbyMax = defaultMinutes, maxMinutes
}

func (s *AppDeployService) standbyWindow(asked int) time.Duration {
	def, limit := s.standbyDefault, s.standbyMax
	if def <= 0 {
		def = DefaultStandbyMinutes
	}
	if limit <= 0 {
		limit = DefaultStandbyMaxMinutes
	}
	return apphost.StandbyWindow(asked, def, limit)
}

// strategyPlan is how one deploy reaches traffic. slots is set when it runs in the idle slot and flips;
// otherwise it is a rolling update, with unavailable saying why when the app asked for more.
type strategyPlan struct {
	slots       SlotRuntime
	state       k8s.AppSlotState
	standby     time.Duration
	kind        string
	unavailable string
}

func (p strategyPlan) idle() k8s.AppSlot { return k8s.OtherSlot(p.state.Live) }

// planStrategy decides the deploy's strategy from the app's setting, the flag and what the cluster runs.
// An app that already serves from its green slot always deploys slot-wise, whatever it asks for now: a
// rolling update would write into the blue Deployment while the Service still selects green.
func (s *AppDeployService) planStrategy(ctx context.Context, deploy *apphost.Deploy, cfg apphost.DeployConfig, target *apphost.App, namespace string) (strategyPlan, error) {
	asked := cfg.DeployStrategy == apphost.StrategyBlueGreen
	slots, ok := s.runtime.(SlotRuntime)
	if !ok {
		plan := strategyPlan{kind: apphost.StrategyRolling}
		if asked {
			plan.unavailable = apphost.UnavailableRuntime
		}
		return plan, nil
	}
	state, err := slots.AppSlotState(ctx, namespace, target)
	if err != nil {
		return strategyPlan{}, fmt.Errorf("read which copy of the app serves: %w", err)
	}
	reason := ""
	if asked {
		reason = s.whyNotBlueGreen(ctx, deploy, cfg, target, state)
	}
	plan := strategyPlan{slots: slots, state: state, kind: apphost.StrategyRolling, unavailable: reason}
	switch {
	case asked && reason == "":
		plan.kind, plan.standby = apphost.StrategyBlueGreen, s.standbyWindow(cfg.StandbyMinutes)
	case state.Live == k8s.SlotGreen:
		// Slot-wise with no warm copies.
	default:
		plan.slots = nil
	}
	return plan, nil
}

// whyNotBlueGreen is the first reason this deploy cannot run in two slots, or "" when it can.
func (s *AppDeployService) whyNotBlueGreen(ctx context.Context, deploy *apphost.Deploy, cfg apphost.DeployConfig, target *apphost.App, state k8s.AppSlotState) string {
	switch {
	case !features.Enabled(ctx, s.flags, features.AppBlueGreen):
		return apphost.UnavailableFlagOff
	case target.Disk != nil:
		return apphost.UnavailableDisk
	case cfg.Replicas == 0:
		return apphost.UnavailableStopped
	case len(cfg.PreDeployCommand) > 0:
		return apphost.UnavailablePreDeploy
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
	namespace string
	pullAuth  *k8s.RegistryAuth
}

func (d slotDeploy) liveName() string {
	return k8s.AppSlotDeploymentName(d.target.Name, d.plan.state.Live)
}

func (d slotDeploy) idleName() string {
	return k8s.AppSlotDeploymentName(d.target.Name, d.plan.idle())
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
	s.setStatus(deploy, apphost.DeployStatusRolling, "", nil)
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout, Strategy: &apphost.StrategyReport{
		Kind: run.plan.kind, Phase: apphost.PhasePreparing, Unavailable: run.plan.unavailable}})
	watched := *deploy
	return deploy, func() {
		s.watchWith(ctx, watched, run.namespace, rolloutSteps{
			waitName: run.idleName(), appName: run.target.Name,
			before: func(ctx context.Context, d *apphost.Deploy) bool { return s.prepareSlot(ctx, d, run) },
			finish: func(ctx context.Context, d *apphost.Deploy) { s.flipSlot(ctx, d, run) },
			fail:   func(ctx context.Context, d *apphost.Deploy, cause error) { s.abortSlot(ctx, d, run, cause) },
		})
	}, nil
}

// prepareSlot adopts the serving copy when it predates slots, then applies the new version into the idle
// slot under the app's lease. It answers false once the deploy has ended.
func (s *AppDeployService) prepareSlot(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) bool {
	if run.plan.state.Live == k8s.SlotBlue {
		if err := run.plan.slots.AdoptBlueSlot(ctx, run.namespace, run.target, deploy.Config.DeployTimeout(s.timeout)); err != nil {
			s.abortSlot(ctx, deploy, run, fmt.Errorf("make the serving copy ready for a switch: %w", err))
			return false
		}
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
	return true, s.applyIdleSlot(ctx, run)
}

// applyIdleSlot writes the new version beside the serving one and does the work every apply does around it.
func (s *AppDeployService) applyIdleSlot(ctx context.Context, run slotDeploy) error {
	if err := run.plan.slots.ApplyAppSlot(ctx, run.namespace, run.workload); err != nil {
		return fmt.Errorf("start the new version beside the serving one: %w", err)
	}
	if err := s.confirmPullAuth(ctx, run.app.ProjectID, run.namespace, run.pullAuth); err != nil {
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
	}
	s.saveReport(deploy, &apphost.DeployReport{Strategy: &report})
	s.finish(deploy, apphost.DeployStatusSucceeded, "", apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true))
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
	if err := run.plan.slots.FlipAppSlot(ctx, run.namespace, run.workload, run.plan.idle(), until); err != nil {
		return time.Time{}, false, fmt.Errorf("switch traffic to the new version: %w", err)
	}
	if err := s.runtime.PruneAppWorkload(ctx, run.namespace, deploy.AppID, run.target.Name, s.stopTimeout); err != nil {
		log.Printf("deploy %s: remove what the app ran under an earlier name: %v", deploy.ID, err)
	}
	return until, true, nil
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
	if err := run.plan.slots.DiscardAppSlot(ctx, run.namespace, run.target.Name, run.app.ID, run.plan.idle()); err != nil {
		log.Printf("deploy %s: remove its new copies: %v", deploy.ID, err)
		report.Rollback.Detail = "The previous version kept serving. The new copies could not be removed and the platform will not retry."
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

func (s *AppDeployService) settleSlotDeploy(ctx context.Context, deploy *apphost.Deploy, slots SlotRuntime, app *apphost.App, namespace string) {
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		log.Printf("resume deploy %s: read the app's slots: %v", deploy.ID, err)
		return
	}
	kind := deploy.Spec.Report.Strategy.Kind
	if state.Deploys[state.Live] == deploy.ID {
		s.saveReport(deploy, &apphost.DeployReport{Strategy: &apphost.StrategyReport{Kind: kind, Phase: apphost.PhaseSwitched}})
		s.finish(deploy, apphost.DeployStatusSucceeded, "", apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true))
		return
	}
	idle := k8s.OtherSlot(state.Live)
	if err := slots.DiscardAppSlot(ctx, namespace, app.Name, app.ID, idle); err != nil {
		log.Printf("resume deploy %s: remove its new copies: %v", deploy.ID, err)
	}
	s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout,
		Strategy: &apphost.StrategyReport{Kind: kind, Phase: apphost.PhaseAborted},
		Rollback: &apphost.RollbackReport{Outcome: apphost.RollbackPreviousKept, Detail: "The platform restarted before the new version was switched in; the previous version kept serving. Deploy again."}})
	s.fail(ctx, deploy, errors.New("the platform restarted before the new version was switched in"), namespace, k8s.AppSlotDeploymentName(app.Name, state.Live))
}

// RetireExpiredStandbys stops the old copies of every project whose standby time has passed, and returns how
// many it stopped. It reads the cluster, so a restart or another replica loses nothing; it runs whether or
// not the flag is on, so copies a switch left warm never outlive their time.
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
		stopped, err := slots.RetireExpiredStandbys(ctx, inst.Namespace, now)
		if err != nil {
			log.Printf("standby sweep: %s: %v", inst.Namespace, err)
		}
		retired += stopped
	}
	return retired
}

var (
	_ SlotRuntime = (*k8s.Client)(nil)
	_ SlotRuntime = (*k8s.MockClient)(nil)
)
