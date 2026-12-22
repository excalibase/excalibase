package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

var errNoAppLimits = detailed(ErrOrgTierUnresolved, "no source for the plan's app limit")

type appLimits struct {
	plans PlanTiers
	tiers TierConfigSource
}

// NewAppLimits caps a project's app count by its organisation's current plan (EXC-524).
func NewAppLimits(plans PlanTiers, tiers TierConfigSource) apphost.AppLimits {
	return appLimits{plans: plans, tiers: tiers}
}

func (l appLimits) MaxApps(ctx context.Context, projectID string) (int, error) {
	if l.plans == nil || l.tiers == nil {
		return 0, errNoAppLimits
	}
	tier, err := l.plans.ProjectPlanTier(ctx, projectID)
	if err != nil {
		return 0, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	tc, err := l.tiers.TierConfig(ctx, tier)
	if err != nil {
		return 0, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	return tc.MaxApps, nil
}
