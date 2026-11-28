package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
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
