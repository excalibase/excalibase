package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"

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
	// ErrSwitchBackInvalid: the version cannot be the app's any more (its image or settings no longer pass).
	ErrSwitchBackInvalid = errors.New("that version cannot run again as the app is configured now")
	// ErrSwitchBackTooOften: the window already holds the most switches it may.
	ErrSwitchBackTooOften = errors.New("switched too often in this standby window: deploy again to switch more")
	// ErrSwitchBackRouteNotWritten: traffic moved but the route (Ingress, certificate) could not be written.
	ErrSwitchBackRouteNotWritten = errors.New("traffic moved back but its route could not be written: switch back again to write it")
)

// SwitchBackResult is the version that serves after a switch, and whether this call moved or recorded
// anything: a retry that finds the work done answers the same version with Moved false.
type SwitchBackResult struct {
	// Deploy is the history entry for the version that serves; nil when traffic moved but it was not recorded.
	Deploy *apphost.Deploy
	Moved  bool
	// Restarted: the standby could not be flipped to, and allowRestart started a new deploy of that version (Deploy);
	// nothing moved yet.
	Restarted bool
	// From and To are the deploys whose copies stopped and started serving, set whenever Moved.
	From, To string
}

// maxSwitchesPerWindow bounds the history entries one standby window can make, so switching back and forth
// cannot push the real deploys out of the keep list and the rollback window.
const maxSwitchesPerWindow = 4

// SwitchBackApp sends the app's traffic back to the deploy whose copies stay warm in the other slot, inside
// its standby window. It takes the app's lease, so no deploy, pause or deletion runs beside it, and it moves
// nothing unless the other slot still runs exactly targetID, ready, with the shape of the version that serves.
// The window is the one the deploy that made the standby set: a switch never extends it, so two sets of
// copies never stay up longer than one window per deploy. The switch is a new entry in the deploy history,
// carrying the frozen config of the version that serves, and the app record follows that version.
// expectedVersion is the app version the caller read; a switch from an older read is refused.
// A call whose traffic already moved to targetID finishes what a failed call left, so it can be repeated.
func (s *AppDeployService) SwitchBackApp(ctx context.Context, projectID, appID, targetID string, expectedVersion int, origin apphost.DeployOrigin, allowRestart bool) (SwitchBackResult, error) {
	result, err := s.switchBackOnce(ctx, projectID, appID, targetID, expectedVersion, origin)
	if err == nil || !allowRestart || !restartable(err) {
		return result, err
	}
	return s.restartVersion(ctx, projectID, appID, targetID, expectedVersion, origin)
}

func (s *AppDeployService) switchBackOnce(ctx context.Context, projectID, appID, targetID string, expectedVersion int, origin apphost.DeployOrigin) (SwitchBackResult, error) {

	if err := s.checkStart(ctx, projectID); err != nil {
		return SwitchBackResult{}, err
	}
	release, err := s.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		return SwitchBackResult{}, err
	}
	defer release()
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return SwitchBackResult{}, err
	}
	return s.switchBackUnderLease(context.WithoutCancel(ctx), app, targetID, expectedVersion, origin)
}

// switchStage says how far a switch to the target has got when a call finds the app.
type switchStage int

const (
	// stageToMove: the target's copies are the warm ones; traffic has still to move.
	stageToMove switchStage = iota
	// stageUnrecorded: traffic already serves from the target, but no history entry says so.
	stageUnrecorded
	// stageRecorded: traffic serves from the target and the history says so.
	stageRecorded
)

// standbyPair is what a switch back swaps: the version that served, the one kept warm, and until when.
type standbyPair struct {
	stage switchStage
	// state is the slots as they were before the flip, whatever the cluster says now.
	state k8s.AppSlotState
	// serving is the entry that stood for the slot that served before the flip; once the switch is recorded,
	// it is the switch's own entry.
	serving *apphost.Deploy
	warm    *apphost.Deploy
	until   time.Time
	slots   SlotRuntime
}

func (s *AppDeployService) switchBackUnderLease(ctx context.Context, app *apphost.App, targetID string, expectedVersion int, origin apphost.DeployOrigin) (SwitchBackResult, error) {
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		return SwitchBackResult{}, err
	}
	pair, err := s.readStandbyPair(ctx, app, namespace, targetID, time.Now())
	if err != nil {
		return SwitchBackResult{}, err
	}
	if pair.stage == stageToMove && app.Version != expectedVersion {
		return SwitchBackResult{}, domain.Refuse(apphost.ErrAppVersionConflict, msgAppVersionAt, app.Version, expectedVersion)
	}
	if err := s.admitFollow(app, pair); err != nil {
		return SwitchBackResult{}, err
	}
	workload, render, err := s.renderStandby(ctx, namespace, app, pair)
	if err != nil {
		return SwitchBackResult{}, err
	}
	run := slotDeploy{
		plan:      strategyPlan{slots: pair.slots, state: pair.state, kind: apphost.StrategyBlueGreen, standby: time.Until(pair.until)},
		app:       app,
		target:    pair.warm.Config.ToAppOf(app, app.Name),
		workload:  workload,
		render:    render,
		namespace: namespace,
	}
	routeErr := s.moveTrafficBack(ctx, run, pair)
	if routeErr != nil && !errors.Is(routeErr, ErrSwitchBackRouteNotWritten) {
		return SwitchBackResult{}, routeErr
	}
	result, err := s.recordSwitchBack(app, pair, origin)
	return result, errors.Join(routeErr, err)
}

// readStandbyPair reads what serves and what is warm, and refuses unless the warm one is the deploy asked for,
// inside its window, with the shape of the serving one. Every refusal happens before anything is written.
// A target that already serves is accepted when the history shows it was switched to, or the version that
// served before it still stands in the other slot: the call that moved the traffic did not finish recording.
func (s *AppDeployService) readStandbyPair(ctx context.Context, app *apphost.App, namespace, targetID string, now time.Time) (standbyPair, error) {
	slots, ok := s.runtime.(SlotRuntime)
	if !ok || app.Disk != nil || targetID == "" {
		return standbyPair{}, ErrSwitchBackNoStandby
	}
	if latest, err := s.deploys.GetLatest(app.ProjectID, app.ID); err != nil {
		return standbyPair{}, fmt.Errorf("look up the app's latest deploy: %w", err)
	} else if latest != nil && (isUnfinished(latest.Status) || latest.Status == apphost.DeployStatusCanary) {
		return standbyPair{}, ErrSwitchBackDeployRunning
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		return standbyPair{}, fmt.Errorf("read which copy of the app serves: %w", err)
	}
	newest, err := s.lastSucceededDeploy(app)
	if err != nil {
		return standbyPair{}, fmt.Errorf("look up the version that serves: %w", err)
	}
	// Before the slots are searched: an id of no deploy is a wrong id, not a missing standby.
	warm, err := s.deployByID(app, targetID)
	if err != nil {
		return standbyPair{}, err
	}
	pair := standbyPair{state: state, serving: newest, slots: slots, warm: warm}
	if err := pair.locate(targetID); err != nil {
		return standbyPair{}, err
	}
	if pair, err = pair.checked(now); err != nil {
		return standbyPair{}, err
	}
	return pair, s.refuseTooManySwitches(app, pair)
}

// refuseTooManySwitches holds a window to maxSwitchesPerWindow switches; one that only finishes a record is let through.
func (s *AppDeployService) refuseTooManySwitches(app *apphost.App, pair standbyPair) error {
	if pair.stage != stageToMove {
		return nil
	}
	switches, err := s.switchesInWindow(app, pair.until)
	if err != nil {
		return fmt.Errorf("count the switches of this window: %w", err)
	}
	if switches >= maxSwitchesPerWindow {
		return ErrSwitchBackTooOften
	}
	return nil
}

// locate says how far the switch to targetID has got, from the slots and the newest entry. state.Live is
// turned back to the slot that served before the flip, so the flip a retry repeats names the same slots.
func (p *standbyPair) locate(targetID string) error {
	if p.serving == nil {
		return ErrSwitchBackNoStandby
	}
	live, idle := p.state.Deploys[p.state.Live], p.state.Deploys[k8s.OtherSlot(p.state.Live)]
	switch {
	case idle == targetID:
		p.stage = stageToMove
	case live == targetID && p.serving.SlotDeployID() == targetID && p.serving.Spec.Report != nil &&
		p.serving.Spec.Report.Strategy != nil && p.serving.Spec.Report.Strategy.SwitchedBackAt != nil:
		p.stage, p.state.Live = stageRecorded, k8s.OtherSlot(p.state.Live)
	case live == targetID:
		p.stage, p.state.Live = stageUnrecorded, k8s.OtherSlot(p.state.Live)
	default:
		return ErrSwitchBackNoStandby
	}
	return nil
}

// checked reads the window and the shape from the entry that holds the standby. A window that ended refuses
// a switch that has still to move traffic; one that moved already is only recorded.
func (p standbyPair) checked(now time.Time) (standbyPair, error) {
	strategy := p.standbyReport()
	if strategy == nil || strategy.StandbyUntil == nil || strategy.Phase != apphost.PhaseStandby {
		return standbyPair{}, ErrSwitchBackNoStandby
	}
	if p.stage != stageRecorded && p.serving.SlotDeployID() != p.state.Deploys[p.state.Live] {
		return standbyPair{}, ErrSwitchBackNoStandby
	}
	p.until = strategy.StandbyUntil.UTC()
	if p.stage == stageToMove && !now.Before(p.until) {
		return standbyPair{}, ErrSwitchBackExpired
	}
	if p.stage != stageRecorded && !apphost.SameShape(p.serving.Config, p.warm.Config) {
		return standbyPair{}, ErrSwitchBackShapeDiffers
	}
	return p, nil
}

func (p standbyPair) standbyReport() *apphost.StrategyReport {
	if p.serving.Spec.Report == nil {
		return nil
	}
	return p.serving.Spec.Report.Strategy
}

func (s *AppDeployService) deployByID(app *apphost.App, id string) (*apphost.Deploy, error) {
	deploy, err := s.deploys.Get(app.ProjectID, app.ID, id)
	if err != nil {
		return nil, fmt.Errorf(errLookUpDeploy, err)
	}
	if deploy == nil {
		return nil, apphost.ErrDeployNotFound
	}
	return deploy, nil
}

// renderStandby renders the warm version as the workload of its slot, so the flip writes the Service,
// policies and route of that version. Nothing is applied: only the shared objects are read from it.
func (s *AppDeployService) renderStandby(ctx context.Context, namespace string, app *apphost.App, pair standbyPair) (*k8s.AppWorkload, k8s.AppRenderOptions, error) {
	cfg := pair.warm.Config
	target := cfg.ToAppOf(app, app.Name)
	render, err := s.baseRender(ctx, app.ProjectID)
	if err != nil {
		return nil, render, err
	}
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

// moveTrafficBack flips the Service, and writes the route again when a retry finds the Service moved already.
// A flip the cluster refuses because the copies are gone or run another version is a missing standby, not a
// fault; a flip that moved traffic but not the route says so.
func (s *AppDeployService) moveTrafficBack(ctx context.Context, run slotDeploy, pair standbyPair) error {
	until := pair.until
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

// recordSwitchBack writes the switch down once traffic moved, in one transaction: a new entry in the history
// for the version that serves, with the standby that undoes it; the entry that stopped serving retired; and
// the app record following the version that serves, so the next edit or resize starts from what runs. A switch
// the history already holds writes nothing, so a retry never undoes an edit made since.
func (s *AppDeployService) recordSwitchBack(app *apphost.App, pair standbyPair, origin apphost.DeployOrigin) (SwitchBackResult, error) {
	if pair.stage == stageRecorded {
		return SwitchBackResult{Deploy: pair.serving}, nil
	}
	moved := SwitchBackResult{Moved: true, From: pair.state.Deploys[pair.state.Live], To: pair.warm.ID}
	entry := s.switchEntry(pair, origin)
	err := s.deploys.RecordSwitch(apphost.SwitchRecord{
		Entry:     entry,
		RetiredID: pair.serving.ID, RetiredReport: retiredReport(pair.serving),
		App: followVersion(app, pair.warm), ExpectedVersion: app.Version,
	})
	if err != nil {
		log.Printf("app %s: traffic moved back but the switch was not recorded: %v", app.ID, err)
		return moved, UnrecordedSwitch(err)
	}
	moved.Deploy = entry
	s.openSurge(context.Background(), entry, pair.serving.SlotDeployID(), entry.CreatedAt, pair.until)
	return moved, nil
}

func (s *AppDeployService) switchEntry(pair standbyPair, origin apphost.DeployOrigin) *apphost.Deploy {
	now := time.Now().UTC()
	until := pair.until
	spec := pair.warm.Spec
	spec.Report = &apphost.DeployReport{Strategy: &apphost.StrategyReport{
		Kind: apphost.StrategyBlueGreen, Phase: apphost.PhaseStandby, StandbyUntil: &until,
		StandbyDeployID: pair.state.Deploys[pair.state.Live], SwitchedBackAt: &now,
	}}
	return &apphost.Deploy{
		ID: uuid.NewString(), AppID: pair.warm.AppID, ProjectID: pair.warm.ProjectID,
		Image: pair.warm.Image, Spec: spec, Config: pair.warm.Config,
		ImageRef: pair.warm.ImageRef, Digest: pair.warm.Digest, Source: origin.Source, CommitSHA: pair.warm.CommitSHA,
		RedeployOf: pair.warm.ID, Kind: apphost.DeployKindDeploy, Status: apphost.DeployStatusSucceeded,
		CreatedBy: origin.Actor, CreatedAt: now, FinishedAt: &now,
	}
}

// followVersion is the app as it is once it runs warm's version. The image is the one the version ran, pinned
// to its digest when it was, so the image watcher (which follows tags only) does not deploy a newer image
// over the switch; the digest is the one the version resolved, and what the watcher saw of the tag is cleared.
func followVersion(app *apphost.App, warm *apphost.Deploy) *apphost.App {
	followed := app.WithConfig(warm.Config)
	followed.ResolvedDigest, followed.ImageWatch = warm.Digest, nil
	return followed
}

// switchesInWindow counts the switches the history holds for the standby window ending at until.
func (s *AppDeployService) switchesInWindow(app *apphost.App, until time.Time) (int, error) {
	deploys, err := s.deploys.ListByApp(app.ProjectID, app.ID, recentDeploysScanned)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, deploy := range deploys {
		report := deploy.Spec.Report
		if report != nil && report.Strategy != nil && report.Strategy.SwitchedBackAt != nil &&
			report.Strategy.StandbyUntil != nil && report.Strategy.StandbyUntil.Equal(until) {
			count++
		}
	}
	return count, nil
}

// admitFollow asks, before traffic moves, whether the app can follow the version: it must still validate, and
// the plan budget must hold its size (a larger version with the budget used up is refused with the budget's
// own refusal). A switch that only finishes a record has moved already, so it is not asked again.
func (s *AppDeployService) admitFollow(app *apphost.App, pair standbyPair) error {
	if pair.stage != stageToMove {
		return nil
	}
	followed := followVersion(app, pair.warm)
	if err := followed.Validate(); err != nil {
		return domain.Refuse(ErrSwitchBackInvalid, "%s", err.Error())
	}
	return s.deploys.AdmitSwitch(followed)
}

// retiredReport is the report of the entry that stopped serving: its strategy says retired, and keeps the rest,
// so the history still shows which entries were switches and in which window.
func retiredReport(deploy *apphost.Deploy) *apphost.DeployReport {
	strategy := apphost.StrategyReport{Kind: apphost.StrategyBlueGreen}
	if deploy.Spec.Report != nil && deploy.Spec.Report.Strategy != nil {
		strategy = *deploy.Spec.Report.Strategy
	}
	strategy.Phase = apphost.PhaseRetired
	return reportWithStrategy(deploy, strategy)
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

// unrecordedSwitch is a switch whose traffic moved and whose record failed. The customer reads what to do and,
// when the cause is a refusal of our own, its sentence; the store's own text stays in the log.
type unrecordedSwitch struct{ cause error }

// UnrecordedSwitch words the failure of a switch's record.
func UnrecordedSwitch(cause error) error { return unrecordedSwitch{cause} }

const msgSwitchUnrecorded = "traffic moved back but the switch could not be recorded: switch back again to record it"

func (u unrecordedSwitch) Error() string { return msgSwitchUnrecorded + ": " + u.cause.Error() }

func (u unrecordedSwitch) Unwrap() error { return u.cause }

// CustomerSentence is what the customer reads of this refusal.
func (u unrecordedSwitch) CustomerSentence() string {
	if words, ok := CustomerWords(u.cause); ok {
		return msgSwitchUnrecorded + ": " + words
	}
	return msgSwitchUnrecorded
}
