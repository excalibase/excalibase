// Package freelimits resolves what an app is held to from its organisation's
// plan (EXC-899): an outbound bandwidth cap and an optional WebSocket ban.
// Verification plays no part: a verified account on Free is limited alike.
package freelimits

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

// PlanTiers answers the plan of a project's organisation as it is now.
type PlanTiers interface {
	ProjectPlanTier(ctx context.Context, projectID string) (domain.TierType, error)
}

// EgressCaps says whether a project has passed its monthly egress allowance in a calendar month (EXC-844).
type EgressCaps interface {
	ProjectOverEgressCap(ctx context.Context, projectID string, month time.Time) (bool, error)
}

// Resolver turns a plan into limits. A nil Resolver, and the flag being off,
// limit nothing.
type Resolver struct {
	flags features.Flags
	table config.FreeLimitsConfig
	plans PlanTiers
	caps  EgressCaps
	now   func() time.Time
}

// WithEgressCaps makes a project over its monthly allowance run at the plan's throttle rate.
func (r *Resolver) WithEgressCaps(caps EgressCaps, now func() time.Time) *Resolver {
	if now == nil {
		now = time.Now
	}
	r.caps, r.now = caps, now
	return r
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
		tier = ""
	}
	return r.ForProjectTier(ctx, projectID, tier)
}

// ForProjectTier is the limits of a project on a plan the caller already read: the plan's, and, once the
// project has passed its monthly egress allowance, no faster than the plan's throttle rate. A throttle
// never raises a rate. When the cap state cannot be read the plan's own rate stays.
func (r *Resolver) ForProjectTier(ctx context.Context, projectID string, tier domain.TierType) config.PlanLimits {
	limits := r.ForTier(ctx, tier)
	if !r.enabled(ctx) || r.caps == nil {
		return limits
	}
	allowance := r.table.CapFor(tier)
	if allowance.MonthlyBytes <= 0 || allowance.ThrottleBitsPerSecond <= 0 {
		return limits
	}
	month := utcMonth(r.now())
	over, err := r.caps.ProjectOverEgressCap(ctx, projectID, month)
	if err != nil {
		log.Printf("free limits: monthly egress cap of %s: %v", projectID, err)
		return limits
	}
	if over && (limits.EgressBitsPerSecond == 0 || allowance.ThrottleBitsPerSecond < limits.EgressBitsPerSecond) {
		limits.EgressBitsPerSecond = allowance.ThrottleBitsPerSecond
	}
	return limits
}

// utcMonth is the first instant of the calendar month, in UTC, that t falls in.
func utcMonth(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// UTCMonth is the month an egress allowance is counted in.
func UTCMonth(t time.Time) time.Time { return utcMonth(t) }
