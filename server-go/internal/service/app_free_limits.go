package service

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// FreeLimitsActor is who a redeploy made to bring an app to its plan's limits is recorded as.
const FreeLimitsActor = "platform: plan limits"

// EnforceFreeLimits brings every running app to the limits of its organisation's plan as it is
// now (EXC-899). The limits are applied when an app is deployed, so without this a plan change, or
// FEATURE_FREELIMITS turned on with apps already running, would reach an app only at its next
// deploy: a downgraded app would stay uncapped and an upgraded one capped. An app already at its
// plan's limits is left alone; the rest are redeployed from what they run, which rolls the pods on
// Kubernetes and recreates the container on a single host. Stopped apps meet the limits on resume.
func (s *AppDeployService) EnforceFreeLimits(ctx context.Context) {
	if s.limits == nil || !s.limitSweep.TryLock() {
		return // nothing resolves limits, or a sweep is running and reads the plans as they are now
	}
	defer s.limitSweep.Unlock()
	instances, err := s.instances.FindAll()
	if err != nil {
		log.Printf("app plan limits: list projects: %v", err)
		return
	}
	seen := map[string]bool{}
	for _, inst := range instances {
		if seen[inst.ProjectID] {
			continue
		}
		seen[inst.ProjectID] = true
		apps, err := s.apps.List(inst.ProjectID)
		if err != nil {
			log.Printf("app plan limits: list apps of %s: %v", inst.ProjectID, err)
			continue
		}
		for _, app := range apps {
			s.enforceFreeLimits(ctx, app)
		}
	}
}

func (s *AppDeployService) enforceFreeLimits(ctx context.Context, app *apphost.App) {
	if app.Status != apphost.StatusRunning {
		return
	}
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil {
		return
	}
	if s.plans == nil {
		return
	}
	// The plan a redeploy would read, so what the sweep compares with is what it would apply.
	tier, err := s.plans.ProjectPlanTier(ctx, app.ProjectID)
	if err != nil {
		log.Printf("app plan limits: %s/%s: read the plan: %v", app.ProjectID, app.ID, err)
		return
	}
	want := s.limits.ForTier(ctx, tier)
	live, known, err := s.runtime.AppliedLimits(ctx, namespace, app)
	if err != nil {
		log.Printf("app plan limits: %s/%s: read what it runs under: %v", app.ProjectID, app.ID, err)
		return
	}
	if app.Internal {
		// An internal service has no public route, so no WebSocket rule to compare.
		want.DenyWebSocket, live.DenyWebSocket = false, false
	}
	if !known || live == want {
		return
	}
	running, err := s.lastSucceededDeploy(app)
	if err != nil || running == nil {
		log.Printf("app plan limits: %s/%s: no deploy to run again (%v)", app.ProjectID, app.ID, err)
		return
	}
	if _, err := s.RedeployApp(ctx, app.ProjectID, app.ID, running.ID, FreeLimitsActor); err != nil {
		log.Printf("app plan limits: %s/%s: redeploy: %v", app.ProjectID, app.ID, err)
	}
}
