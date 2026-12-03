package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
)

type appPreviewLimits struct {
	plans PlanTiers
	tiers TierConfigSource
}

// NewAppPreviewLimits caps a project's live app previews by its organisation's current plan (EXC-660).
func NewAppPreviewLimits(plans PlanTiers, tiers TierConfigSource) apppreviews.Limits {
	return appPreviewLimits{plans: plans, tiers: tiers}
}

func (l appPreviewLimits) MaxAppPreviews(ctx context.Context, projectID string) (int, error) {
	if l.plans == nil || l.tiers == nil {
		return 0, errNoAppLimits
	}
	tier, err := l.plans.ProjectPlanTier(ctx, projectID)
	if err != nil {
		return 0, tierUnresolved(err)
	}
	tc, err := l.tiers.TierConfig(ctx, tier)
	if err != nil {
		return 0, tierUnresolved(err)
	}
	return tc.MaxAppPreviews, nil
}

func tierUnresolved(err error) error {
	return fmt.Errorf(wrapWithCause, ErrOrgTierUnresolved, err)
}

const wrapWithCause = "%w: %v"
