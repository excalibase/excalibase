package service

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// OperationAppLimits holds an app's lease while its plan limits are brought up to date.
const OperationAppLimits ProjectOperation = "app plan limits"

const (
	// limitSweepEvery is how often the leader looks at every running app once more, so a plan
	// change taken by another replica reaches apps without a restart.
	limitSweepEvery = 10 * time.Minute
	// limitPause is the wait between two apps a sweep changed: one rollout at a time, with room
	// for the cluster to settle before the next.
	limitPause = 5 * time.Second
)

// RequestFreeLimitsSweep records that a plan changed. The leading replica's sweeper acts on it at its
// next tick; a replica that is not leading only keeps the mark, and the leader's periodic look
// (limitSweepEvery) finds the same difference.
func (s *AppDeployService) RequestFreeLimitsSweep(context.Context) { s.limitsDirty.Store(true) }

// StartFreeLimitSweeper brings running apps to their plan's limits while this replica leads (EXC-899):
// once after the rollout sweeper has settled the deploys left unfinished, again whenever a plan
// changed, and every limitSweepEvery so a change made on another replica is found. Returns its stop.
func (s *AppDeployService) StartFreeLimitSweeper(ctx context.Context, leader LeaderChecker, tick time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(tick)
		defer ticker.Stop()
		for {
			s.limitSweepIfLeader(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (s *AppDeployService) limitSweepIfLeader(ctx context.Context, leader LeaderChecker) {
	if !s.rolloutsResumed.Load() || (s.limitHook == nil && !s.freeLimitsDue()) {
		return
	}
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("app plan limits: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if s.limitHook != nil {
		s.limitHook(ctx)
	}
	if s.freeLimitsDue() {
		s.EnforceFreeLimits(ctx)
	}
}

// SetLimitSweepHook runs a step on every sweeper tick of the leading replica, before it looks for apps to
// change. The monthly egress cap uses it, so the replica that decides a throttle is the one that applies it.
func (s *AppDeployService) SetLimitSweepHook(hook func(ctx context.Context)) { s.limitHook = hook }

// freeLimitsDue: a change asked for, no pass yet, or the periodic look is due.
func (s *AppDeployService) freeLimitsDue() bool {
	s.mu.Lock()
	last := s.lastLimitSweep
	s.mu.Unlock()
	return s.limitsDirty.Load() || last.IsZero() || time.Since(last) >= limitSweepEvery
}

// EnforceFreeLimits brings every running app to the limits of its organisation's plan as it is now
// (EXC-899). Limits are applied when an app is deployed, so without this a plan change, or
// FEATURE_FREELIMITS on with apps already running, would reach an app only at its next deploy.
// It changes only the limits, in place and with no deploy of its own: nothing is superseded, no
// deploy row is written and no image is resolved. One app at a time, each given time to settle.
// A request made while a pass runs makes it run again when it ends.
func (s *AppDeployService) EnforceFreeLimits(ctx context.Context) {
	if s.limits == nil {
		return
	}
	s.limitsDirty.Store(true)
	for s.limitsDirty.Load() && ctx.Err() == nil {
		if !s.limitSweep.TryLock() {
			return // the pass that holds it looks at the flag again once it lets go
		}
		if s.limitsDirty.Swap(false) {
			s.enforceFreeLimitsPass(ctx)
			s.mu.Lock()
			s.lastLimitSweep = time.Now()
			s.mu.Unlock()
		}
		s.limitSweep.Unlock()
	}
}

// RuntimeLimiter brings the per-project function runtimes to their plan's limits (EXC-899).
type RuntimeLimiter interface {
	EnforceRuntimeLimits(ctx context.Context)
}

// SetRuntimeLimiter makes every limits pass also bring function runtimes to their plan's limits.
func (s *AppDeployService) SetRuntimeLimiter(limiter RuntimeLimiter) { s.runtimeLimiter = limiter }

func (s *AppDeployService) enforceFreeLimitsPass(ctx context.Context) {
	if !s.appHostingOff.Load() {
		s.enforceAppLimits(ctx)
	}
	if s.runtimeLimiter != nil && ctx.Err() == nil {
		s.runtimeLimiter.EnforceRuntimeLimits(ctx)
	}
}

func (s *AppDeployService) enforceAppLimits(ctx context.Context) {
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
			if ctx.Err() != nil {
				return
			}
			if s.enforceFreeLimits(ctx, app) {
				s.pauseBetweenApps(ctx)
			}
		}
	}
}

func (s *AppDeployService) pauseBetweenApps(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(s.limitPause):
	}
}

// servedDeploy is the deploy whose workload the app is running, once nothing is in flight for it:
// no rollout here or on another replica, and the newest deploy neither pending nor rolling (which
// includes a restore of the previous revision being waited on). A newest deploy that failed leaves
// the last succeeded one serving, so that is the one answered: skipping it would let an app dodge
// a plan's limits with a deploy that fails on purpose. No succeeded deploy means nothing serves.
func (s *AppDeployService) servedDeploy(app *apphost.App) (*apphost.Deploy, bool) {
	s.mu.Lock()
	_, rolling := s.active[app.ID]
	s.mu.Unlock()
	if rolling {
		return nil, false
	}
	latest, err := s.deploys.GetLatest(app.ProjectID, app.ID)
	if err != nil || latest == nil || isUnfinished(latest.Status) {
		return nil, false
	}
	served, err := s.lastServedDeploy(app)
	return served, err == nil && served != nil
}

// lastServedDeploy is the newest deploy that succeeded, whatever started it.
func (s *AppDeployService) lastServedDeploy(app *apphost.App) (*apphost.Deploy, error) {
	deploys, err := s.deploys.ListByApp(app.ProjectID, app.ID, recentDeploysScanned)
	if err != nil {
		return nil, err
	}
	for _, deploy := range deploys {
		if deploy.Status == apphost.DeployStatusSucceeded {
			return deploy, nil
		}
	}
	return nil, nil
}

// enforceFreeLimits answers whether it changed the app.
func (s *AppDeployService) enforceFreeLimits(ctx context.Context, app *apphost.App) bool {
	if app.Status != apphost.StatusRunning {
		return false
	}
	if _, ok := s.servedDeploy(app); !ok {
		return false
	}
	namespace, err := s.namespaceFor(app.ProjectID)
	if err != nil || s.plans == nil {
		return false
	}
	// The plan a deploy would read, so what is compared with is what it would apply.
	tier, err := s.plans.ProjectPlanTier(ctx, app.ProjectID)
	if err != nil {
		log.Printf("app plan limits: %s/%s: read the plan: %v", app.ProjectID, app.ID, err)
		return false
	}
	want, known := s.limits.ForProjectTierChecked(ctx, app.ProjectID, tier)
	if !known {
		return false // the monthly cap state cannot be read; rolling pods on a guess would flap them
	}
	live, known, err := s.runtime.AppliedLimits(ctx, namespace, app)
	if err != nil {
		log.Printf("app plan limits: %s/%s: read what it runs under: %v", app.ProjectID, app.ID, err)
		return false
	}
	if app.Internal {
		// An internal service has no public route, so no WebSocket rule to compare.
		want.DenyWebSocket, live.DenyWebSocket = false, false
	}
	if !known || live == want {
		return false
	}
	return s.applyFreeLimits(ctx, app, namespace)
}

func (s *AppDeployService) applyFreeLimits(ctx context.Context, app *apphost.App, namespace string) bool {
	release, err := s.holdApp(ctx, app.ProjectID, app.ID, OperationAppLimits)
	if err != nil {
		return false // a deploy or another change holds the app; the next pass looks again
	}
	defer release()
	// With the lease held, look again: a deploy may have started between the check and the claim.
	served, ok := s.servedDeploy(app)
	if !ok {
		return false
	}
	running, ok := s.liveDeploy(ctx, app, namespace, served)
	if !ok {
		return false
	}
	target := running.Config.ToApp(app.ID, app.ProjectID, app.Name)
	target.Disk = app.Disk
	route := s.routeOptions(ctx, app.ProjectID)
	limits := s.limits.ForProject(ctx, app.ProjectID)
	if err := s.runtime.ApplyAppLimits(ctx, namespace, target, limits, route); err != nil {
		log.Printf("app plan limits: %s/%s: %v", app.ProjectID, app.ID, err)
		return errors.Is(err, k8s.ErrAppRollout)
	}
	if s.domainSync != nil {
		if err := s.domainSync(ctx, namespace, target); err != nil {
			log.Printf("app plan limits: %s/%s: custom domains: %v", app.ProjectID, app.ID, err)
		}
	}
	return true
}

// liveDeploy is the deploy whose workload runs, so the route is rebuilt from what is deployed. A deploy
// that failed after its rollback was refused keeps serving its own copies, which the last succeeded deploy
// no longer describes. A live deploy that cannot be read or found is left for the next pass.
func (s *AppDeployService) liveDeploy(ctx context.Context, app *apphost.App, namespace string, served *apphost.Deploy) (*apphost.Deploy, bool) {
	id, err := s.runtime.LiveAppDeploy(ctx, namespace, app)
	if err != nil {
		log.Printf("app plan limits: %s/%s: read the live deploy: %v", app.ProjectID, app.ID, err)
		return nil, false
	}
	if id == "" || id == served.ID {
		return served, true
	}
	live, err := s.deploys.Get(app.ProjectID, app.ID, id)
	if err != nil || live == nil {
		log.Printf("app plan limits: %s/%s: the live deploy %s is not on record", app.ProjectID, app.ID, id)
		return nil, false
	}
	return live, true
}
