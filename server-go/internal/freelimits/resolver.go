// Package freelimits resolves what an app is held to from its organisation's
// plan (EXC-899): an outbound bandwidth cap and an optional WebSocket ban.
// Verification plays no part: a verified account on Free is limited alike.
package freelimits

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// PlanTiers answers the plan of a project's organisation as it is now.
type PlanTiers interface {
	ProjectPlanTier(ctx context.Context, projectID string) (domain.TierType, error)
}

// Resolver turns a plan into limits. A nil Resolver, and the flag being off,
// limit nothing.
type Resolver struct {
	flags features.Flags
	table config.FreeLimitsConfig
	plans PlanTiers
}

func New(flags features.Flags, table config.FreeLimitsConfig, plans PlanTiers) *Resolver {
	return &Resolver{flags: flags, table: table, plans: plans}
}

func (r *Resolver) enabled(ctx context.Context) bool {
	return r != nil && features.Enabled(ctx, r.flags, features.FreeLimits)
}

// ForTier is the limits of a plan the caller already read.
func (r *Resolver) ForTier(ctx context.Context, tier domain.TierType) config.PlanLimits {
	if !r.enabled(ctx) {
		return config.PlanLimits{}
	}
	return r.table.For(tier)
}

// ForProject reads the project's plan. When it cannot be read the answer is the
// Free limits, never none.
func (r *Resolver) ForProject(ctx context.Context, projectID string) config.PlanLimits {
	if !r.enabled(ctx) {
		return config.PlanLimits{}
	}
	if r.plans == nil {
		return r.table.For("")
	}
	tier, err := r.plans.ProjectPlanTier(ctx, projectID)
	if err != nil {
		return r.table.For("")
	}
	return r.table.For(tier)
}
