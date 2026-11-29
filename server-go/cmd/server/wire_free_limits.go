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
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newFreeLimits resolves an app's limits from its organisation's plan, the one
// table FREELIMITS_* configures (EXC-899). With FEATURE_FREELIMITS off it
// limits nothing.
func newFreeLimits(cfg config.AppConfig, plans freelimits.PlanTiers) *freelimits.Resolver {
	return freelimits.New(cfg.Features(), cfg.FreeLimits, plans)
}

// wireAppFreeLimits holds the apps the deploy service renders, and their custom
// domains, to their plan's limits.
func wireAppFreeLimits(cfg config.AppConfig, apps *service.AppDeployService, instances storage.InstanceStore, orgs service.OrgFinder) {
	apps.SetFreeLimits(newFreeLimits(cfg, service.NewOrgPlanTiers(instances, orgs)))
}

// wireFunctionFreeLimits caps each project's function runtime at its plan's egress limit.
func wireFunctionFreeLimits(cfg config.AppConfig, functions *handler.FunctionHandler) {
	functions.SetFreeLimits(newFreeLimits(cfg, nil))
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

// freeLimitSweep brings running apps to their plan's limits.
type freeLimitSweep interface {
	EnforceFreeLimits(ctx context.Context)
}

// reconcileFreeLimitsAtBoot caps the apps that were already running when FEATURE_FREELIMITS
// was turned on, which would otherwise keep running unlimited until their next deploy.
// It runs in the background, once, and only with the flag on.
func reconcileFreeLimitsAtBoot(ctx context.Context, cfg config.AppConfig, apps freeLimitSweep) {
	if apps == nil || !features.Enabled(ctx, cfg.Features(), features.FreeLimits) {
		return
	}
	go apps.EnforceFreeLimits(context.WithoutCancel(ctx))
}
