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

const logPromote = "promote %s: %v"

// errPromoteMoved: the canary serves everything but the promote was not recorded. The deploy stays promoting, and the
// next sweep records it.
var errPromoteMoved = errors.New("traffic moved to the canary but the promote was not recorded")

// strategyOf is a copy of the deploy's strategy report, a canary's when it has none.
func strategyOf(deploy *apphost.Deploy) apphost.StrategyReport {
	if report := deploy.Spec.Report; report != nil && report.Strategy != nil {
		return *report.Strategy
	}
	return apphost.StrategyReport{Kind: apphost.StrategyCanary}
}

// withoutPromote is the report of a promote that ended in phase.
func withoutPromote(strategy apphost.StrategyReport, phase, failure string) apphost.StrategyReport {
	strategy.Phase, strategy.PromoteAt, strategy.PromoteVersion, strategy.PromoteName, strategy.PromoteError = phase, nil, 0, "", failure
	strategy.PromoteGrown = false
	return strategy
}

// promoting is true for a canary whose promote was accepted and has not ended.
func promoting(deploy *apphost.Deploy) bool {
	return deploy.Promoting()
}

// resumePromotes finishes promotes nothing in this process is finishing: the one that accepted them restarted, or could
// not take the app's lease. Two replicas finishing one is harmless: each step is decided again under the lease.
func (s *AppDeployService) resumePromotes(ctx context.Context) {
	records, err := s.deploys.ListCanaries()
	if err != nil {
		log.Printf("canary sweep: list promotes: %v", err)
		return
	}
	for _, record := range records {
		if promoting(record) {
			s.watchPromote(ctx, record)
		}
	}
}

// watchPromote finishes the promote in the background, unless this process already does.
func (s *AppDeployService) watchPromote(ctx context.Context, deploy *apphost.Deploy) {
	if _, running := s.promotes.LoadOrStore(deploy.ID, true); running {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.async(func() {
		defer s.promotes.Delete(deploy.ID)
		s.finishPromote(ctx, deploy)
	})
}

// finishPromote scales the canary to the app's count, waits for every copy with no lease held, then takes the lease
// again and switches. Copies that do not get ready are scaled back and the canary keeps its share.
func (s *AppDeployService) finishPromote(ctx context.Context, accepted *apphost.Deploy) {
	var grown slotDeploy
	if !s.promoteStep(ctx, accepted, func(deploy *apphost.Deploy, run slotDeploy) error {
		grown = run
		if err := s.scaleCanary(ctx, deploy, run, int32(deploy.Config.Replicas)); err != nil {
			return err
		}
		s.recordGrown(deploy)
		s.billCanary(ctx, deploy, deploy.Config.Replicas, time.Now().Add(deploy.Config.DeployTimeout(s.timeout)+preparedSlotGrace))
		return nil
	}) {
		return
	}
	waitErr := s.runtime.WaitForAppRollout(ctx, grown.namespace, grown.idleName(), accepted.ID, accepted.Config.DeployTimeout(s.timeout))
	s.promoteStep(ctx, accepted, func(deploy *apphost.Deploy, run slotDeploy) error {
		if waitErr != nil {
			return fmt.Errorf("%w: the canary's copies did not all get ready, so it keeps its share: %v", k8s.ErrAppRollout, waitErr)
		}
		return s.switchToCanary(ctx, deploy, run)
	})
}

// promoteStep runs one step of the promote under the app's lease, after checking that it is still the promote that was
// accepted and may still happen; anything that changed meanwhile ends it. It answers whether the step was done.
func (s *AppDeployService) promoteStep(ctx context.Context, accepted *apphost.Deploy, step func(*apphost.Deploy, slotDeploy) error) bool {
	release, err := s.holdAppForDeploy(ctx, accepted.ProjectID, accepted.AppID)
	if err != nil {
		log.Printf("promote %s: the app is busy, left for the next sweep: %v", accepted.ID, err)
		return false
	}
	defer release()
	app, err := s.lookupApp(accepted.ProjectID, accepted.AppID)
	if err != nil {
		log.Printf(logPromote, accepted.ID, err)
		return false
	}
	deploy, err := s.deployByID(app, accepted.ID)
	if err != nil || !promoting(deploy) || !strategyOf(deploy).PromoteAt.Equal(*strategyOf(accepted).PromoteAt) {
		return false
	}
	run, err := s.liveCanaryRun(ctx, app, deploy)
	if errors.Is(err, errCanaryServes) {
		s.settlePromote(ctx, app, deploy)
		return false
	}
	if unread := err != nil && !errors.Is(err, ErrCanaryNotRunning); unread && time.Now().Before(s.promoteLimit(deploy)) {
		log.Printf("promote %s: read its canary, left for the next sweep: %v", deploy.ID, err)
		return false
	}
	if err == nil {
		err = s.mayPromote(ctx, app, deploy)
	}
	if err == nil {
		err = step(deploy, run)
	}
	if err != nil && !errors.Is(err, errPromoteMoved) {
		s.endPromote(ctx, deploy, run, err)
	}
	return err == nil
}

// promoteLimit is when a promote whose canary still cannot be read is given up.
func (s *AppDeployService) promoteLimit(deploy *apphost.Deploy) time.Time {
	return strategyOf(deploy).PromoteAt.Add(deploy.Config.DeployTimeout(s.timeout) + preparedSlotGrace)
}

// settlePromote finishes a promote whose traffic moved before it could be recorded: the old copies get their stop time
// and are billed as after any switch.
func (s *AppDeployService) settlePromote(ctx context.Context, app *apphost.App, deploy *apphost.Deploy) {
	if err := s.recordLanded(app, deploy); err != nil {
		log.Printf(logPromote, deploy.ID, err)
		return
	}
	slots, ok := s.runtime.(SlotRuntime)
	namespace, err := s.namespaceFor(app.ProjectID)
	if !ok || err != nil {
		return
	}
	var state k8s.AppSlotState
	if app, err = s.asPromoted(ctx, namespace, app, deploy); err == nil {
		state, err = slots.AppSlotState(ctx, namespace, app)
	}
	if err != nil {
		log.Printf("promote %s: read its old copies, the standby sweep stops them: %v", deploy.ID, err)
		return
	}
	s.closeSurge(ctx, deploy.ProjectID, deploy.AppID)
	// A key of its own: the switch may have recorded the warm copies under the deploy's before its record failed.
	s.stampOldSlotAs(ctx, deploy.ID+"/late", deploy, slots, app, namespace, state)
}

// mayPromote asks again what was asked when the promote was accepted: the copies took a while to come up.
func (s *AppDeployService) mayPromote(ctx context.Context, app *apphost.App, deploy *apphost.Deploy) error {
	if !features.Enabled(ctx, s.flags, features.AppCanary) {
		return ErrCanaryOff
	}
	if want := strategyOf(deploy).PromoteVersion; app.Version != want {
		return fmt.Errorf(msgAppVersionAt, apphost.ErrAppVersionConflict, app.Version, want)
	}
	return s.checkStart(ctx, app.ProjectID)
}

// endPromote puts a promote that did not finish back to a running canary at its own count, and says why. The caller
// holds the app's lease.
func (s *AppDeployService) endPromote(ctx context.Context, deploy *apphost.Deploy, run slotDeploy, cause error) {
	log.Printf(logPromote, deploy.ID, cause)
	grown := strategyOf(deploy).PromoteGrown
	if run.plan.canary != nil {
		run.workload = nil // nothing to make copies from: they are only taken away
		if err := s.scaleCanary(ctx, deploy, run, run.plan.canary.copies); err != nil {
			log.Printf("promote %s: scale the canary back: %v", deploy.ID, err)
		} else {
			grown = false
		}
	}
	if !errors.Is(cause, ErrCanaryNotRunning) {
		s.billCanary(ctx, deploy, endedCopies(deploy, grown), s.canaryRecordUntil(deploy))
	}
	strategy := withoutPromote(strategyOf(deploy), apphost.PhaseCanary, promoteFailure(cause))
	if err := s.deploys.UpdateReport(deploy.ID, reportWithStrategy(deploy, strategy)); err != nil {
		log.Printf("promote %s: report why it ended: %v", deploy.ID, err)
	}
}

// recordGrown writes down that the canary was scaled to the app's count, so whoever ends the promote bills what runs.
// Unwritten, an end that cannot scale it back bills its own count: too little rather than copies that may not run.
func (s *AppDeployService) recordGrown(deploy *apphost.Deploy) {
	strategy := strategyOf(deploy)
	strategy.PromoteGrown = true
	if err := s.deploys.UpdateReport(deploy.ID, reportWithStrategy(deploy, strategy)); err != nil {
		log.Printf("promote %s: record that the canary grew: %v", deploy.ID, err)
	}
}

// endedCopies is how many copies a canary is left with by a promote that did not finish.
func endedCopies(deploy *apphost.Deploy, grown bool) int {
	if grown {
		return deploy.Config.Replicas
	}
	return int(canaryCopiesOf(deploy))
}

// promoteFailure is the cause in words safe to show a customer.
func promoteFailure(cause error) string {
	switch {
	case errors.Is(cause, apphost.ErrAppVersionConflict):
		return "the app was changed while the canary's copies came up; check it and promote again"
	case errors.Is(cause, k8s.ErrAppRollout):
		return "the canary's copies did not all get ready, so it keeps its share of the traffic"
	case errors.Is(cause, ErrCanaryOff):
		return ErrCanaryOff.Error()
	}
	return "the promote did not finish, so the canary keeps its share of the traffic; try again"
}
