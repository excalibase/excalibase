package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const errLookUpDeploy = "look up deploy: %w"

// Why a switch back is refused. Each is the caller's to act on, not a fault of the platform.
var (
	// ErrSwitchBackOff is answered while blue-green is off: the route does not exist.
	ErrSwitchBackOff = errors.New("switching back is not available")
	// ErrSwitchBackNoStandby: nothing warm is there to go back to, or it is not the deploy asked for.
	ErrSwitchBackNoStandby = errors.New("no standby: the previous version is not running beside the serving one")
	// ErrSwitchBackExpired: the standby window ended; the old copies are stopped or about to be.
	ErrSwitchBackExpired = errors.New("the standby window has ended: deploy that version again to run it")
	// ErrSwitchBackDeployRunning: a deploy of the app has not finished, and it decides what serves.
	ErrSwitchBackDeployRunning = errors.New("a deploy of this app is still running: wait for it to finish")
	// ErrSwitchBackShapeDiffers: the two versions differ in port, internal ports, egress or database references,
	// which the shared Service and policies are written from.
	ErrSwitchBackShapeDiffers = errors.New("the two versions differ in port, internal ports, egress or database references: deploy that version again instead")
	// ErrSwitchBackRouteNotWritten: traffic moved but the route (Ingress, certificate) could not be written.
	ErrSwitchBackRouteNotWritten = errors.New("traffic moved back but its route could not be written: switch back again to write it")
)

// SwitchBackApp sends the app's traffic back to the deploy whose copies stay warm in the other slot, inside
// its standby window. It takes the app's lease, so no deploy, pause or deletion runs beside it, and it moves
// nothing unless the other slot still runs exactly targetID, ready, with the shape of the version that serves.
// The slot that stops serving gets the standby window in its turn, so the switch can be undone the same way.
func (s *AppDeployService) SwitchBackApp(ctx context.Context, projectID, appID, targetID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	if !features.Enabled(ctx, s.flags, features.AppBlueGreen) {
		return nil, ErrSwitchBackOff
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
	return s.switchBackUnderLease(context.WithoutCancel(ctx), app, targetID, origin)
}

// standbyPair is the two deploys a switch back swaps: the one serving and the one kept warm.
type standbyPair struct {
	state   k8s.AppSlotState
	serving *apphost.Deploy
	warm    *apphost.Deploy
	slots   SlotRuntime
}

func (s *AppDeployService) switchBackUnderLease(ctx context.Context, app *apphost.App, targetID string, origin apphost.DeployOrigin) (*apphost.Deploy, error) {
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		return nil, err
	}
	pair, err := s.readStandbyPair(ctx, app, namespace, targetID, time.Now())
	if err != nil {
		return nil, err
	}
	workload, render, err := s.renderStandby(ctx, namespace, app, pair)
	if err != nil {
		return nil, err
	}
	window := s.standbyWindow(apphost.ConfigFromApp(app).StandbyMinutes)
	until := time.Now().UTC().Add(window)
	run := slotDeploy{
		plan:      strategyPlan{slots: pair.slots, state: pair.state, kind: apphost.StrategyBlueGreen, standby: window},
		app:       app,
		target:    pair.warm.Config.ToApp(app.ID, app.ProjectID, app.Name),
		workload:  workload,
		render:    render,
		namespace: namespace,
	}
	if err := s.moveTrafficBack(ctx, run, pair, until); err != nil {
		return nil, err
	}
	s.recordSwitchBack(pair, until)
	return pair.warm, nil
}

// readStandbyPair reads what serves and what is warm, and refuses unless the warm one is the deploy asked for,
// inside its window, with the shape of the serving one. Every refusal happens before anything is written.
func (s *AppDeployService) readStandbyPair(ctx context.Context, app *apphost.App, namespace, targetID string, now time.Time) (standbyPair, error) {
	slots, ok := s.runtime.(SlotRuntime)
	if !ok || app.Disk != nil {
		return standbyPair{}, ErrSwitchBackNoStandby
	}
	if latest, err := s.deploys.GetLatest(app.ProjectID, app.ID); err != nil {
		return standbyPair{}, fmt.Errorf("look up the app's latest deploy: %w", err)
	} else if latest != nil && isUnfinished(latest.Status) {
		return standbyPair{}, ErrSwitchBackDeployRunning
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		return standbyPair{}, fmt.Errorf("read which copy of the app serves: %w", err)
	}
	if warmID := state.Deploys[k8s.OtherSlot(state.Live)]; targetID == "" || warmID != targetID {
		return standbyPair{}, ErrSwitchBackNoStandby
	}
	servingID := state.Deploys[state.Live]
	serving, warm, err := s.bothDeploys(app, servingID, targetID)
	if err != nil {
		return standbyPair{}, err
	}
	if err := standbyWindowOpen(serving, now); err != nil {
		return standbyPair{}, err
	}
	if !apphost.SameShape(serving.Config, warm.Config) {
		return standbyPair{}, ErrSwitchBackShapeDiffers
	}
	return standbyPair{state: state, serving: serving, warm: warm, slots: slots}, nil
}

func (s *AppDeployService) bothDeploys(app *apphost.App, servingID, warmID string) (serving, warm *apphost.Deploy, err error) {
	for _, id := range []string{servingID, warmID} {
		deploy, err := s.deploys.Get(app.ProjectID, app.ID, id)
		if err != nil {
			return nil, nil, fmt.Errorf(errLookUpDeploy, err)
		}
		if deploy == nil {
			return nil, nil, apphost.ErrDeployNotFound
		}
		if id == servingID {
			serving = deploy
		} else {
			warm = deploy
		}
	}
	return serving, warm, nil
}

// standbyWindowOpen reads the serving deploy's report, which says until when the old copies stay warm.
func standbyWindowOpen(serving *apphost.Deploy, now time.Time) error {
	report := serving.Spec.Report
	if report == nil || report.Strategy == nil || report.Strategy.Phase != apphost.PhaseStandby || report.Strategy.StandbyUntil == nil {
		return ErrSwitchBackNoStandby
	}
	if !now.Before(*report.Strategy.StandbyUntil) {
		return ErrSwitchBackExpired
	}
	return nil
}

// renderStandby renders the warm version as the workload of its slot, so the flip writes the Service,
// policies and route of that version. Nothing is applied: only the shared objects are read from it.
func (s *AppDeployService) renderStandby(ctx context.Context, namespace string, app *apphost.App, pair standbyPair) (*k8s.AppWorkload, k8s.AppRenderOptions, error) {
	cfg := pair.warm.Config
	target := cfg.ToApp(app.ID, app.ProjectID, app.Name)
	render := s.render
	render.Limits = s.limits.ForProjectTier(ctx, app.ProjectID, cfg.Tier)
	render.EnvRevision = strconv.Itoa(pair.warm.Revision)
	render.DeployID = pair.warm.ID
	workload, err := k8s.RenderAppWorkload(namespace, target, s.resolver, render)
	if err != nil {
		return nil, render, fmt.Errorf("render the version to switch back to: %w", err)
	}
	inSlot, err := workload.IntoSlot(k8s.OtherSlot(pair.state.Live))
	if err != nil {
		return nil, render, err
	}
	return inSlot, render, nil
}

// moveTrafficBack flips the Service. A flip the cluster refuses because the copies are gone or run another
// version is a missing standby, not a fault; a flip that moved traffic but not the route says so.
func (s *AppDeployService) moveTrafficBack(ctx context.Context, run slotDeploy, pair standbyPair, until time.Time) error {
	err := s.flipOnce(ctx, run, until)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, k8s.ErrTrafficMovedRouteNotWritten):
		return fmt.Errorf(wrapWithCause, ErrSwitchBackRouteNotWritten, err)
	case s.flipLanded(ctx, pair.warm, run):
		s.markOldSlot(ctx, run, until)
		return nil
	case errors.Is(err, k8s.ErrAppRollout):
		return fmt.Errorf(wrapWithCause, ErrSwitchBackNoStandby, err)
	}
	return fmt.Errorf("switch traffic back: %w", err)
}

// recordSwitchBack says on both deploys what happened: the one serving again keeps a standby of its own,
// pointing at the one that just stopped, so the switch can be undone inside the new window.
func (s *AppDeployService) recordSwitchBack(pair standbyPair, until time.Time) {
	now := time.Now().UTC()
	s.saveReport(pair.warm, reportWithStrategy(pair.warm, apphost.StrategyReport{
		Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseStandby, StandbyUntil: &until,
		StandbyDeployID: pair.serving.ID, SwitchedBackAt: &now,
	}))
	s.saveReport(pair.serving, reportWithStrategy(pair.serving, apphost.StrategyReport{
		Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseRetired,
	}))
}

// reportWithStrategy is the deploy's report with its strategy replaced and everything else kept.
func reportWithStrategy(deploy *apphost.Deploy, strategy apphost.StrategyReport) *apphost.DeployReport {
	report := apphost.DeployReport{}
	if deploy.Spec.Report != nil {
		report = *deploy.Spec.Report
	}
	report.Strategy = &strategy
	return &report
}
