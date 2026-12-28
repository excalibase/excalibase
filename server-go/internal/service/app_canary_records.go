package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// errCanaryServes refuses an abort of a canary whose promote moved traffic but was never recorded.
var errCanaryServes = domain.Refuse(ErrCanaryNotRunning, "it already serves all traffic")

// errCanaryNoService refuses to record a canary ended while nothing says where the app's traffic goes.
var errCanaryNoService = domain.Refuse(ErrCanaryNotRunning, "the app's Service is missing, so where its traffic goes is unknown: deploy it again")

// asRun is the app under the name its canary runs by: an edit renames the app at once, the cluster only with the
// next deploy. An app with no canary is answered as it is; one whose canary cannot be looked up is an error.
func (s *AppDeployService) asRun(ctx context.Context, namespace string, app *apphost.App) (*apphost.App, error) {
	if _, ok := s.runtime.(CanaryRuntime); !ok {
		return app, nil
	}
	info, found, err := s.canaryNow(ctx, namespace, app.ID, time.Now())
	if err != nil {
		return nil, fmt.Errorf("look for the app's canary: %w", err)
	}
	if !found || info.AppName == "" || info.AppName == app.Name {
		return app, nil
	}
	run := *app
	run.Name = info.AppName
	return &run, nil
}

// asPromoted is the app under the name its canary runs by, also once a promote switched to it: the cluster then has no
// canary left to find the name from.
func (s *AppDeployService) asPromoted(ctx context.Context, namespace string, app *apphost.App, deploy *apphost.Deploy) (*apphost.App, error) {
	name := strategyOf(deploy).PromoteName
	if !promoting(deploy) || name == "" {
		return s.asRun(ctx, namespace, app)
	}
	run := *app
	run.Name = name
	return &run, nil
}

// refuseServing refuses to remove the copies of a deploy recorded as the one that serves, whatever the cluster
// calls them: that could leave the app with none.
func (s *AppDeployService) refuseServing(app *apphost.App, deployID string) error {
	if deployID == "" {
		return nil
	}
	deploy, err := s.deploys.Get(app.ProjectID, app.ID, deployID)
	if err != nil {
		return fmt.Errorf("read the canary's deploy: %w", err)
	}
	if deploy != nil && deploy.Status == apphost.DeployStatusSucceeded {
		return fmt.Errorf("deploy %s is marked a canary in the cluster but recorded as serving; its copies are kept", deployID)
	}
	return nil
}

// abortedImage reports whether the app's last deploy of the digest was a canary that was aborted: the image
// watcher leaves that image alone, and a person may still deploy it.
func (s *AppDeployService) abortedImage(app *apphost.App, digest string) (bool, error) {
	deploys, err := s.deploys.ListByApp(app.ProjectID, app.ID, recentDeploysScanned)
	if err != nil {
		return false, fmt.Errorf("read the app's deploy history: %w", err)
	}
	for _, deploy := range deploys {
		if deploy.Digest == digest {
			return deploy.Status == apphost.DeployStatusAborted, nil
		}
	}
	return false, nil
}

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
		if promoting(record) || now.Before(s.canaryRecordUntil(record)) {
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
	run, err := s.asRun(ctx, namespace, app)
	if err != nil {
		log.Printf(msgSweepApp, app.ID, err)
		return false
	}
	state, err := slots.AppSlotState(ctx, namespace, run)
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
	return s.recordLanded(app, deploy)
}

// recordLanded records a promote that moved traffic but was never written down. The old copies get their stop time
// from the flip, or from the standby sweep.
func (s *AppDeployService) recordLanded(app *apphost.App, deploy *apphost.Deploy) error {
	if _, err := s.deploys.FinishCanary(deploy.ID, apphost.DeployStatusSucceeded, "", time.Now().UTC(),
		apphost.StatusAfterDeploy(true, deploy.Config.Replicas, true)); err != nil {
		return fmt.Errorf("record the promote that already moved traffic: %w", err)
	}
	strategy := withoutPromote(strategyOf(deploy), apphost.PhaseSwitched, "")
	if err := s.deploys.UpdateReport(deploy.ID, reportWithStrategy(deploy, strategy)); err != nil {
		log.Printf("deploy %s of app %s: report its promote: %v", deploy.ID, app.ID, err)
	}
	return nil
}

// IsCanary reports whether the deploy is recorded as a running canary.
func (s *AppDeployService) IsCanary(_ context.Context, deployID string) (bool, error) {
	records, err := s.deploys.ListCanaries()
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(records, func(deploy *apphost.Deploy) bool { return deploy.ID == deployID }), nil
}
