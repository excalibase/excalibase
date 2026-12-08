package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// errCanaryServes refuses an abort of a canary whose promote moved traffic but was never recorded.
var errCanaryServes = fmt.Errorf("%w: it already serves all traffic", ErrCanaryNotRunning)

// sweepCanaryRecords ends canary records the cluster no longer runs once their hold has passed: a recreated
// Service, or a promote whose record write failed, leaves one that would block a switch back for ever.
func (s *AppDeployService) sweepCanaryRecords(ctx context.Context, now time.Time) int {
	records, err := s.deploys.ListCanaries()
	if err != nil {
		log.Printf("canary sweep: list canary deploys: %v", err)
		return 0
	}
	ended := 0
	for _, record := range records {
		if ctx.Err() != nil {
			break
		}
		if now.Before(s.canaryRecordUntil(record)) {
			continue
		}
		if s.endLostCanary(ctx, record) {
			ended++
		}
	}
	return ended
}

// canaryRecordUntil is when the record's hold ends, from its report, or when the report never landed, from
// when it was created plus its deploy's time and its hold.
func (s *AppDeployService) canaryRecordUntil(deploy *apphost.Deploy) time.Time {
	if report := deploy.Spec.Report; report != nil && report.Strategy != nil && report.Strategy.CanaryUntil != nil {
		return *report.Strategy.CanaryUntil
	}
	hold := time.Duration(apphost.CanaryHold(deploy.Config.CanaryHoldMinutes)) * time.Minute
	return deploy.CreatedAt.Add(deploy.Config.DeployTimeout(s.timeout) + hold)
}

// endLostCanary ends one record under the app's lease, unless the cluster still runs it as a canary: the
// cluster sweep owns those.
func (s *AppDeployService) endLostCanary(ctx context.Context, record *apphost.Deploy) bool {
	release, err := s.holdAppForDeploy(ctx, record.ProjectID, record.AppID)
	if err != nil {
		log.Printf("canary sweep: app %s is busy, its canary record is left for the next sweep: %v", record.AppID, err)
		return false
	}
	defer release()
	app, err := s.lookupApp(record.ProjectID, record.AppID)
	if err != nil {
		log.Printf(msgSweepApp, record.AppID, err)
		return false
	}
	deploy, err := s.deployByID(app, record.ID)
	if err != nil || deploy.Status != apphost.DeployStatusCanary {
		return false
	}
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		log.Printf(msgSweepApp, app.ID, err)
		return false
	}
	slots, ok := s.runtime.(SlotRuntime)
	if !ok {
		return false
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		log.Printf("canary sweep: app %s: read which copy serves: %v", app.ID, err)
		return false
	}
	if state.Canary != "" && state.Deploys[state.Canary] == deploy.ID {
		return false
	}
	if err := s.endCanaryRecord(ctx, app, deploy, apphost.CanaryAbortHoldEnded); err != nil {
		log.Printf("canary sweep: end the canary record of app %s: %v", app.ID, err)
		return false
	}
	log.Printf("canary sweep: ended deploy %s of app %s, which the cluster no longer ran as a canary", deploy.ID, app.ID)
	return true
}

// endCanaryRecord aborts a canary, or records it promoted when its version already serves everything. The
// caller holds the app's lease.
func (s *AppDeployService) endCanaryRecord(ctx context.Context, app *apphost.App, deploy *apphost.Deploy, reason string) error {
	err := s.abortCanaryHeld(ctx, app, deploy, reason)
	if !errors.Is(err, errCanaryServes) {
		return err
	}
	if _, err := s.deploys.FinishCanary(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now().UTC(),
		apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true)); err != nil {
		return fmt.Errorf("record the promote that already moved traffic: %w", err)
	}
	return nil
}
