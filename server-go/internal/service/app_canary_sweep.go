package service

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// SweepCanaries ends every canary whose hold has passed, whose copies are unhealthy, whose deploy no longer
// stands for it, or that never started within its deploy's time, and returns how many it ended. It reads the
// cluster, so a restart or another replica loses nothing, and decides again under each app's lease before it
// writes. It runs whether or not canary deploys are on, so a canary never outlives the flag.
func (s *AppDeployService) SweepCanaries(ctx context.Context, now time.Time) int {
	canaries, ok := s.runtime.(CanaryRuntime)
	if !ok || s.instances == nil {
		return 0
	}
	instances, err := s.instances.FindAll()
	if err != nil {
		log.Printf("canary sweep: list projects: %v", err)
		return 0
	}
	ended := 0
	seen := map[string]bool{}
	for _, inst := range instances {
		if inst.Namespace == "" || seen[inst.Namespace] || ctx.Err() != nil {
			continue
		}
		seen[inst.Namespace] = true
		if k8s.DeletedProjectNamespaceGone(ctx, s.namespaces, inst) {
			continue // its namespace is confirmed gone and nothing there can answer
		}
		list, err := canaries.Canaries(ctx, inst.Namespace, now)
		if err != nil {
			// One unreadable app must not keep the others' canaries running: the readable ones are still swept.
			log.Printf("canary sweep: %s: %v", inst.Namespace, err)
		}
		for _, info := range list {
			if s.canaryVerdict(inst.ProjectID, info, now) != "" && s.endCanaryFromSweep(ctx, inst.ProjectID, inst.Namespace, info.AppID, now) {
				ended++
			}
		}
	}
	ended += s.sweepCanaryRecords(ctx, now)
	s.resumePromotes(ctx)
	return ended
}

// canaryVerdict is why the sweep ends the canary, "" while it may run on.
func (s *AppDeployService) canaryVerdict(projectID string, info k8s.CanaryInfo, now time.Time) string {
	var deploy *apphost.Deploy
	if info.DeployID != "" {
		var err error
		if deploy, err = s.deploys.Get(projectID, info.AppID, info.DeployID); err != nil {
			// An unread deploy is not a missing one: the canary runs on until the next tick reads it.
			log.Printf("canary sweep: read deploy %s of app %s: %v", info.DeployID, info.AppID, err)
			return ""
		}
	}
	if deploy != nil && deploy.Status == apphost.DeployStatusSucceeded {
		log.Printf("canary sweep: app %s: deploy %s is marked a canary but recorded as serving; its copies are kept", info.AppID, deploy.ID)
		return ""
	}
	if info.Phase == k8s.CanaryStarting {
		return s.startingVerdict(deploy, info, now)
	}
	switch {
	case deploy == nil || deploy.Status != apphost.DeployStatusCanary:
		return apphost.CanaryAbortStopped
	case info.Problem != "":
		return apphost.CanaryAbortUnhealthy
	case promoting(deploy):
		return ""
	case info.Until.IsZero() || !now.Before(info.Until):
		return apphost.CanaryAbortHoldEnded
	}
	return ""
}

// startingVerdict ends a canary whose deploy ended without opening it at once, and any other once its deploy's
// time and a grace have passed since it began: a platform that died mid-start leaves nothing running for ever.
func (s *AppDeployService) startingVerdict(deploy *apphost.Deploy, info k8s.CanaryInfo, now time.Time) string {
	if deploy != nil && !isUnfinished(deploy.Status) {
		return apphost.CanaryAbortNeverReady
	}
	timeout := apphost.DeployConfig{}.DeployTimeout(s.timeout)
	if deploy != nil {
		timeout = deploy.Config.DeployTimeout(s.timeout)
	}
	if now.Before(info.Since.Add(timeout + preparedSlotGrace)) {
		return ""
	}
	return apphost.CanaryAbortNeverReady
}

// endCanaryFromSweep takes the app's lease, reads its canary again and ends it only if the verdict still holds:
// a promote, an abort or a new deploy may have ended or replaced it since the list was read.
func (s *AppDeployService) endCanaryFromSweep(ctx context.Context, projectID, namespace, appID string, now time.Time) bool {
	release, err := s.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		log.Printf("canary sweep: app %s is busy, left for the next sweep: %v", appID, err)
		return false
	}
	defer release()
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		log.Printf(msgSweepApp, appID, err)
		return false
	}
	info, found, err := s.canaryNow(ctx, namespace, appID, now)
	if err != nil || !found {
		return false
	}
	reason := s.canaryVerdict(projectID, info, now)
	if reason == "" {
		return false
	}
	if info.AppName != "" {
		run := *app
		run.Name = info.AppName
		app = &run
	}
	if err := s.endSweptCanary(ctx, app, namespace, info, reason); err != nil {
		log.Printf("canary sweep: end the canary of app %s: %v", appID, err)
		return false
	}
	log.Printf("canary sweep: ended the canary of app %s (%s)", appID, reason)
	return true
}

func (s *AppDeployService) canaryNow(ctx context.Context, namespace, appID string, now time.Time) (k8s.CanaryInfo, bool, error) {
	canaries, ok := s.runtime.(CanaryRuntime)
	if !ok {
		return k8s.CanaryInfo{}, false, errNoCanaryRuntime
	}
	list, err := canaries.Canaries(ctx, namespace, now)
	for _, info := range list {
		if info.AppID == appID {
			return info, true, nil
		}
	}
	return k8s.CanaryInfo{}, false, err
}

// endSweptCanary removes the canary and records why on its deploy: a live canary ends aborted, a starting one's
// deploy (if it still runs) fails.
func (s *AppDeployService) endSweptCanary(ctx context.Context, app *apphost.App, namespace string, info k8s.CanaryInfo, reason string) error {
	if err := s.removeCanary(ctx, namespace, app, info.Slot); err != nil {
		return err
	}
	if info.DeployID == "" {
		return nil
	}
	deploy, err := s.deploys.Get(app.ProjectID, app.ID, info.DeployID)
	if err != nil || deploy == nil {
		return err
	}
	if isUnfinished(deploy.Status) {
		s.saveReport(deploy, &apphost.DeployReport{Stage: apphost.StageRollout,
			Strategy: &apphost.StrategyReport{Kind: apphost.StrategyCanary, Phase: apphost.PhaseAborted, AbortReason: reason}})
		s.finish(deploy, apphost.DeployStatusFailed, "the canary did not start in time", "")
		return nil
	}
	if _, err := s.deploys.FinishCanary(deploy.ID, apphost.DeployStatusAborted, "", time.Now().UTC(), ""); err != nil {
		return err
	}
	s.reportCanaryEnd(app, deploy.ID, reason)
	s.restoreServingImage(app, deploy)
	return nil
}
