package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newFreeLimits resolves an app's limits from its organisation's plan, the one
// table FREELIMITS_* configures (EXC-899). With FEATURE_FREELIMITS off it
// limits nothing.
func newFreeLimits(cfg config.AppConfig, plans freelimits.PlanTiers, caps freelimits.EgressCaps) *freelimits.Resolver {
	resolver := freelimits.New(cfg.Features(), cfg.FreeLimits, plans)
	if caps != nil {
		resolver.WithEgressCaps(caps, time.Now)
	}
	return resolver
}

// wireAppFreeLimits holds the apps the deploy service renders, and their custom
// domains, to their plan's limits.
func wireAppFreeLimits(cfg config.AppConfig, apps *service.AppDeployService, instances storage.InstanceStore, orgs service.OrgFinder, caps freelimits.EgressCaps) {
	apps.SetFreeLimits(newFreeLimits(cfg, service.NewOrgPlanTiers(instances, orgs), caps))
}

// wireFunctionFreeLimits caps each project's function runtime at its plan's egress limit, throttled
// like the project's apps once it passes its monthly allowance.
func wireFunctionFreeLimits(cfg config.AppConfig, functions *handler.FunctionHandler, instances storage.InstanceStore, orgs service.OrgFinder, caps freelimits.EgressCaps) {
	functions.SetFreeLimits(newFreeLimits(cfg, service.NewOrgPlanTiers(instances, orgs), caps))
}

// egressLimitInterval is how often a single host looks for a capped app the
// engine restarted: the longest such an app can run uncapped.
const egressLimitInterval = 2 * time.Second

// startEgressLimitWatcher sets the plan's outbound cap again on every capped
// app the engine restarts by its own policy, which loses the qdisc with its network namespace.
func startEgressLimitWatcher(cfg config.AppConfig, runtime *dockerapps.Runtime) {
	if runtime == nil || cfg.SingleHostApps.EgressLimiterImage == "" ||
		!features.Enabled(context.Background(), cfg.Features(), features.FreeLimits) {
		return
	}
	go runtime.KeepEgressLimited(context.Background(), egressLimitInterval, func(err error) {
		log.Printf("WARN: app egress limits: %v", err)
	})
}

const (
	freeLimitsSweepLockID   int64 = 0x6672_6c6d_7473_0899
	freeLimitsSweepInterval       = 10 * time.Second
	// reasonNoLimiterImage: a single host with the flag on and no limiter image cannot hold an app to its cap.
	reasonNoLimiterImage = "no_limiter_image"
	// reasonSharedFunctionRuntime: a single host has one function runtime for every project, so none can be capped alone.
	reasonSharedFunctionRuntime = "shared_function_runtime"
)

// startFreeLimitSweeper brings running apps to their plan's limits on the leading replica only
// (EXC-899): once at boot after the rollout sweeper has settled unfinished deploys (so call it
// after startAppRolloutSweeper), and again after each plan change. Off with the flag. A single host
// that has the flag on but no limiter image cannot cap an app; that is said at boot and in a metric
// an alert can read, because a log line alone goes unseen.
func startFreeLimitSweeper(cfg config.AppConfig, sqlStore storage.PlatformStore, apps *service.AppDeployService, functions *handler.FunctionHandler) func() {
	noop := func() {
		// nothing to hold apps to
	}
	if apps == nil || !features.Enabled(context.Background(), cfg.Features(), features.FreeLimits) {
		return noop
	}
	warnIfLimitsCannotBeEnforced(cfg)
	if !cfg.AppHostingEnabled {
		apps.NoRolloutsToSettle() // function runtimes are still capped; there are no deploys to wait for
	}
	if functions != nil {
		apps.SetRuntimeLimiter(functions)
	}
	return apps.StartFreeLimitSweeper(context.Background(), service.NewLeadership(leaderLock(sqlStore, freeLimitsSweepLockID)), freeLimitsSweepInterval)
}

func warnIfLimitsCannotBeEnforced(cfg config.AppConfig) {
	missing := cfg.ProvisionerMode == "docker" && cfg.SingleHostApps.EgressLimiterImage == ""
	metrics.SetFreeLimitsUnenforced(reasonNoLimiterImage, missing)
	sharedRuntime := cfg.ProvisionerMode == "docker"
	metrics.SetFreeLimitsUnenforced(reasonSharedFunctionRuntime, sharedRuntime)
	if sharedRuntime {
		log.Printf("WARN: FEATURE_FREELIMITS is on, but a single host runs every project's functions in one shared runtime: function traffic has no per-project bandwidth cap")
	}
	if missing {
		log.Printf("WARN: FEATURE_FREELIMITS is on but APP_EGRESS_LIMITER_IMAGE is not set: apps with a bandwidth cap cannot be deployed or changed, and running apps stay uncapped")
	}
}
