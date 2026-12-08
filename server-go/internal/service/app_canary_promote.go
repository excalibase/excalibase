package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// PromoteCanary starts making the running canary the version that serves and answers at once, with the deploy still a
// canary in phase promoting: its copies are scaled to the app's count while traffic stays split, then the blue-green
// switch moves everything to them and keeps the old copies warm for a switch back. The promote is recorded on the
// deploy, so a restart or another replica finishes it, and nothing holds the app's lease while the copies come up: an
// abort, a pause and the health sweep all still end it. It is refused unless deployID is the live canary and the
// app is still at expectedVersion. Asking again while it runs changes nothing.
func (s *AppDeployService) PromoteCanary(ctx context.Context, projectID, appID, deployID string, expectedVersion int) (*apphost.Deploy, error) {
	if !features.Enabled(ctx, s.flags, features.AppCanary) {
		return nil, ErrCanaryOff
	}
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}
	deploy, err := s.acceptPromote(context.WithoutCancel(ctx), projectID, appID, deployID, expectedVersion)
	if err != nil {
		return nil, err
	}
	s.watchPromote(ctx, deploy)
	return s.deploys.Get(projectID, appID, deployID)
}

// acceptPromote checks the promote under the app's lease and records it.
func (s *AppDeployService) acceptPromote(ctx context.Context, projectID, appID, deployID string, expectedVersion int) (*apphost.Deploy, error) {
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
	if app.Version != expectedVersion {
		return nil, fmt.Errorf(msgAppVersionAt, apphost.ErrAppVersionConflict, app.Version, expectedVersion)
	}
	run, err := s.liveCanaryRun(ctx, app, deploy)
	if err != nil {
		return nil, err
	}
	if promoting(deploy) {
		return deploy, nil
	}
	if err := s.admitPromote(ctx, deploy, run); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	strategy := strategyOf(deploy)
	strategy.Phase, strategy.PromoteAt, strategy.PromoteVersion, strategy.PromoteError = apphost.PhasePromoting, &now, expectedVersion, ""
	strategy.PromoteName = run.app.Name
	report := reportWithStrategy(deploy, strategy)
	if err := s.deploys.UpdateReport(deploy.ID, report); err != nil {
		return nil, fmt.Errorf("record the promote: %w", err)
	}
	deploy.Spec.Report = report
	return deploy, nil
}

// liveCanaryRun is the switch a promote makes: the canary's version rendered into its slot at the app's count of
// copies, from the deploy's frozen config. It refuses unless the deploy is a canary that the cluster runs, live.
func (s *AppDeployService) liveCanaryRun(ctx context.Context, app *apphost.App, deploy *apphost.Deploy) (slotDeploy, error) {
	slots, ok := s.runtime.(SlotRuntime)
	if !ok || deploy.Status != apphost.DeployStatusCanary {
		return slotDeploy{}, ErrCanaryNotRunning
	}
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		return slotDeploy{}, err
	}
	if app, err = s.asPromoted(ctx, namespace, app, deploy); err != nil {
		return slotDeploy{}, err
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		return slotDeploy{}, fmt.Errorf(msgReadSlotState, err)
	}
	if state.Live != "" && state.Deploys[state.Live] == deploy.ID {
		return slotDeploy{}, errCanaryServes
	}
	if state.Canary == "" || state.CanaryPhase != k8s.CanaryLive || state.Deploys[state.Canary] != deploy.ID {
		return slotDeploy{}, ErrCanaryNotRunning
	}
	cfg := deploy.Config
	target := cfg.ToApp(app.ID, app.ProjectID, app.Name)
	render, err := s.baseRender(ctx, app.ProjectID)
	if err != nil {
		return slotDeploy{}, err
	}
	render.Limits = s.limits.ForProjectTier(ctx, app.ProjectID, cfg.Tier)
	render.EnvRevision = strconv.Itoa(deploy.Revision)
	render.DeployID = deploy.ID
	if render.PullAuth, err = s.pullAuth(app, cfg.Image); err != nil {
		return slotDeploy{}, err
	}
	workload, err := k8s.RenderAppWorkload(namespace, target, s.resolver, render)
	if err != nil {
		return slotDeploy{}, fmt.Errorf("render the canary's version: %w", err)
	}
	inSlot, err := workload.IntoSlot(state.Canary)
	if err != nil {
		return slotDeploy{}, err
	}
	plan := strategyPlan{slots: slots, state: state, kind: apphost.StrategyCanary, standby: s.standbyWindow(cfg.StandbyMinutes),
		canary: &canaryPlan{copies: canaryCopiesOf(deploy)}}
	return slotDeploy{plan: plan, app: app, target: target, workload: inSlot, render: render, namespace: namespace}, nil
}

func canaryCopiesOf(deploy *apphost.Deploy) int32 {
	if report := deploy.Spec.Report; report != nil && report.Strategy != nil && report.Strategy.CanaryCopies > 0 {
		return int32(report.Strategy.CanaryCopies)
	}
	return 1
}

// admitPromote refuses a promote the plan or the cluster has no room for.
func (s *AppDeployService) admitPromote(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	replicas := deploy.Config.Replicas
	_, tier, err := s.appTier(ctx, run.app, replicas)
	if err != nil {
		return err
	}
	return s.admitSlots(ctx, run.namespace, deploy, tier, replicas, true)
}

func (s *AppDeployService) scaleCanary(ctx context.Context, deploy *apphost.Deploy, run slotDeploy, copies int32) error {
	canaries, ok := run.plan.slots.(CanaryRuntime)
	if !ok {
		return errNoCanaryRuntime
	}
	return canaries.ScaleCanary(ctx, run.namespace, run.target.Name, run.app.ID,
		k8s.CanaryScale{DeployID: deploy.ID, Slot: run.plan.idle(), Replicas: copies, Workload: run.workload})
}

// switchToCanary is the blue-green switch to the canary's slot, then the record: the deploy succeeded and the old
// copies stay warm for the standby window. An error that is not errPromoteMoved means traffic did not move.
func (s *AppDeployService) switchToCanary(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	until := time.Now().UTC().Add(run.plan.standby)
	err := s.flipOnce(ctx, run, until)
	routeStale := errors.Is(err, k8s.ErrTrafficMovedRouteNotWritten)
	if err != nil && !routeStale {
		if !s.flipLanded(ctx, deploy, run) {
			return fmt.Errorf("switch traffic to the canary: %w", err)
		}
		s.markOldSlot(ctx, run, until)
	}
	s.closeSurge(ctx, deploy.ProjectID, deploy.AppID)
	s.recordWarmCopies(ctx, deploy, run, until)
	s.stopOldSlotWhenNothingIsKept(ctx, deploy, run)
	now := time.Now().UTC()
	if _, recordErr := s.deploys.FinishCanary(deploy.ID, apphost.DeployStatusSucceeded, "", now, apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true)); recordErr != nil {
		return fmt.Errorf(wrapWithCause, errPromoteMoved, recordErr)
	}
	previous := strategyOf(deploy)
	strategy := apphost.StrategyReport{Kind: apphost.StrategyCanary, Phase: apphost.PhaseStandby, StandbyUntil: &until,
		StandbyDeployID: run.plan.state.Deploys[run.plan.state.Live], CanaryCopies: previous.CanaryCopies, CanaryPercent: previous.CanaryPercent}
	if routeStale {
		log.Printf("deploy %s: %v", deploy.ID, err)
		strategy.PromoteError = "the canary serves everything, but its route (Ingress or certificate) could not be written: deploy again to write it"
	}
	s.saveReport(deploy, &apphost.DeployReport{Strategy: &strategy})
	return nil
}
