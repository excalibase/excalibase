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

// PromoteCanary makes the running canary the version that serves: its copies are scaled to the app's count
// while traffic stays split, then the blue-green switch moves everything to them and keeps the old copies warm
// for a switch back. It holds the app's lease throughout, so no deploy, abort or sweep runs beside it, and it is
// refused unless deployID is the live canary and the app is still at expectedVersion. Copies that do not get
// ready are scaled back and the canary keeps running.
func (s *AppDeployService) PromoteCanary(ctx context.Context, projectID, appID, deployID string, expectedVersion int) (*apphost.Deploy, error) {
	if !features.Enabled(ctx, s.flags, features.AppCanary) {
		return nil, ErrCanaryOff
	}
	if err := s.checkStart(ctx, projectID); err != nil {
		return nil, err
	}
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
		return nil, fmt.Errorf("%w: it is at version %d, not %d", apphost.ErrAppVersionConflict, app.Version, expectedVersion)
	}
	ctx = context.WithoutCancel(ctx)
	run, err := s.liveCanaryRun(ctx, app, deploy)
	if err != nil {
		return nil, err
	}
	if err := s.growCanary(ctx, deploy, run); err != nil {
		return nil, err
	}
	if err := s.switchToCanary(ctx, deploy, run); err != nil {
		return nil, err
	}
	return s.deployByID(app, deployID)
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
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		return slotDeploy{}, fmt.Errorf(msgReadSlotState, err)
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

// growCanary scales the canary to the app's count once the cluster has room, and waits until every copy is ready.
// Traffic stays split meanwhile. Copies that do not get ready are scaled back to the canary's own count.
func (s *AppDeployService) growCanary(ctx context.Context, deploy *apphost.Deploy, run slotDeploy) error {
	canaries, ok := run.plan.slots.(CanaryRuntime)
	if !ok {
		return ErrCanaryNotRunning
	}
	replicas := deploy.Config.Replicas
	_, tier, err := s.appTier(ctx, run.app, replicas)
	if err != nil {
		return err
	}
	if err := s.admitSlots(ctx, run.namespace, deploy, tier, replicas, true); err != nil {
		return err
	}
	if err := canaries.ScaleCanary(ctx, run.namespace, run.target.Name, run.app.ID, k8s.CanaryScale{DeployID: deploy.ID, Slot: run.plan.idle(), Replicas: int32(replicas), Workload: run.workload}); err != nil {
		return fmt.Errorf("scale the canary to the app's copies: %w", err)
	}
	waitErr := s.runtime.WaitForAppRollout(ctx, run.namespace, run.idleName(), deploy.ID, deploy.Config.DeployTimeout(s.timeout))
	if waitErr == nil {
		return nil
	}
	if err := canaries.ScaleCanary(ctx, run.namespace, run.target.Name, run.app.ID, k8s.CanaryScale{DeployID: deploy.ID, Slot: run.plan.idle(), Replicas: run.plan.canary.copies, Workload: run.workload}); err != nil {
		log.Printf("deploy %s: scale the canary back after a promote that did not get ready: %v", deploy.ID, err)
	}
	return fmt.Errorf("%w: the canary's copies did not all get ready, so it keeps its share: %v", k8s.ErrAppRollout, waitErr)
}

// switchToCanary is the blue-green switch to the canary's slot, then the record: the deploy succeeded and the old
// copies stay warm for the standby window.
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
	s.stopOldSlotWhenNothingIsKept(ctx, deploy, run)
	now := time.Now().UTC()
	if _, recordErr := s.deploys.FinishCanary(deploy.ID, apphost.DeployStatusSucceeded, "", now, apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true)); recordErr != nil {
		return fmt.Errorf("traffic moved to the canary but the promote was not recorded: %w", recordErr)
	}
	strategy := apphost.StrategyReport{Kind: apphost.StrategyCanary, Phase: apphost.PhaseStandby, StandbyUntil: &until,
		StandbyDeployID: run.plan.state.Deploys[run.plan.state.Live], CanaryCopies: int(run.plan.canary.copies)}
	if previous := deploy.Spec.Report; previous != nil && previous.Strategy != nil {
		strategy.CanaryPercent = previous.Strategy.CanaryPercent
	}
	s.saveReport(deploy, &apphost.DeployReport{Strategy: &strategy})
	if routeStale {
		return fmt.Errorf("%w: the canary serves everything, but deploy again to write its route", err)
	}
	return nil
}
