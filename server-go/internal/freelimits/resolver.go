// Package freelimits resolves what an app is held to from its organisation's
// plan (EXC-899): an outbound bandwidth cap and an optional WebSocket ban.
// Verification plays no part: a verified account on Free is limited alike.
package freelimits

import (
	"context"
	"log"
	"sync"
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

	// seen is the last cap answer read for each project, so a short database error does not flap an app.
	mu        sync.Mutex
	seen      map[string]seenCap
	seenMonth time.Time
}

type seenCap struct {
	month time.Time
	over  bool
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
	limits, _ := r.ForProjectChecked(ctx, projectID)
	return limits
}

// ForProjectChecked is ForProject and whether the answer can be trusted: false when the plan or the
// monthly cap state could not be read, so a sweeper leaves a running workload alone instead of rolling it on a guess.
func (r *Resolver) ForProjectChecked(ctx context.Context, projectID string) (config.PlanLimits, bool) {
	if !r.enabled(ctx) {
		return config.PlanLimits{}, true
	}
	if r.plans == nil {
		return r.table.For(""), true
	}
	tier, err := r.plans.ProjectPlanTier(ctx, projectID)
	if err != nil {
		return r.ForProjectTier(ctx, projectID, ""), false
	}
	return r.ForProjectTierChecked(ctx, projectID, tier)
}

// Enabled says whether plan limits are on.
func (r *Resolver) Enabled(ctx context.Context) bool { return r.enabled(ctx) }

// ForProjectTier is the limits of a project on a plan the caller already read: the plan's, and, once the
// project has passed its monthly egress allowance, no faster than the plan's throttle rate. A throttle
// never raises a rate.
func (r *Resolver) ForProjectTier(ctx context.Context, projectID string, tier domain.TierType) config.PlanLimits {
	limits, _ := r.ForProjectTierChecked(ctx, projectID, tier)
	return limits
}

// ForProjectTierChecked is ForProjectTier and whether the cap state was known. When it cannot be read the
// last answer given for the project this month stands; with none, the project is held to the throttle (never
// to the plan rate) and known is false, so a sweeper can leave the app alone until the state is readable.
func (r *Resolver) ForProjectTierChecked(ctx context.Context, projectID string, tier domain.TierType) (config.PlanLimits, bool) {
	limits := r.ForTier(ctx, tier)
	if !r.enabled(ctx) || r.caps == nil {
		return limits, true
	}
	allowance := r.table.CapFor(tier)
	if allowance.MonthlyBytes <= 0 || allowance.ThrottleBitsPerSecond <= 0 {
		return limits, true
	}
	over, known := r.overCap(ctx, projectID)
	if over && (limits.EgressBitsPerSecond == 0 || allowance.ThrottleBitsPerSecond < limits.EgressBitsPerSecond) {
		limits.EgressBitsPerSecond = allowance.ThrottleBitsPerSecond
	}
	return limits, known
}

// overCap reads the project's cap state for this month and remembers it; on a read error it answers the
// remembered state, or, with none, over (fail closed) and unknown.
func (r *Resolver) overCap(ctx context.Context, projectID string) (over, known bool) {
	month := utcMonth(r.now())
	over, err := r.caps.ProjectOverEgressCap(ctx, projectID, month)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil {
		if r.seen == nil || r.seenMonth != month {
			r.seen, r.seenMonth = map[string]seenCap{}, month // past months' answers are never read again
		}
		r.seen[projectID] = seenCap{month: month, over: over}
		return over, true
	}
	log.Printf("free limits: monthly egress cap of %s: %v", projectID, err)
	if last, ok := r.seen[projectID]; ok && last.month.Equal(month) {
		return last.over, true
	}
	return true, false
}

// utcMonth is the first instant of the calendar month, in UTC, that t falls in.
func utcMonth(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// UTCMonth is the month an egress allowance is counted in.
func UTCMonth(t time.Time) time.Time { return utcMonth(t) }
