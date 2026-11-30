package egresscap

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
)

// keepMonths is how many calendar months of cap records are kept.
const (
	keepMonths = 3
	pruneEvery = time.Hour
)

// Cap is one project passing its allowance in one month.
type Cap struct {
	ProjectID, ProjectName, OwnerID, OrgID, Tier string
	// Month is the first instant of the calendar month, UTC.
	Month             time.Time
	TxBytes, CapBytes int64
	ThrottleBps       int64
}

// Notice is what the owner is told.
type Notice struct {
	OwnerID, ProjectName string
	TxBytes, CapBytes    int64
	ThrottleBps          int64
	ResetsAt             time.Time
}

// Usage adds up the bytes each project sent in a month, from the meter.
type Usage interface {
	MonthTxBytes(ctx context.Context, month time.Time) (map[string]float64, error)
}

// Directory says who owns each live project and on what plan.
type Directory interface {
	ReviewDirectory(ctx context.Context) (apps []behaviour.Subject, projects map[string]behaviour.Subject, err error)
}

// Ledger keeps which projects are capped in which month. The resolver reads it to throttle.
type Ledger interface {
	// RecordCap stores the cap and answers whether it was new for the project and month.
	RecordCap(ctx context.Context, c Cap) (bool, error)
	UnnotifiedCaps(ctx context.Context, month time.Time) ([]Cap, error)
	MarkNotified(ctx context.Context, projectID string, month, at time.Time) error
	PruneCaps(ctx context.Context, before time.Time) error
}

// Reviews is where the admin review list gets its rows.
type Reviews interface {
	RecordFinding(ctx context.Context, f behaviour.Finding, now time.Time, rules behaviour.Rules) (behaviour.Outcome, error)
}

// Notifier tells a project's owner. Nil means nobody is mailed.
type Notifier interface {
	OverCap(ctx context.Context, notice Notice) error
}

// Deps wires an Enforcer.
type Deps struct {
	Usage     Usage
	Directory Directory
	Ledger    Ledger
	Reviews   Reviews
	Notifier  Notifier
	// OnChange asks the free-limits sweeper to bring running apps to their limits now.
	OnChange func()
}

// Enforcer runs on the metrics loop of the leading replica.
type Enforcer struct {
	deps   Deps
	limits config.FreeLimitsConfig
	rules  behaviour.Rules
	now    func() time.Time

	lastCheck, lastPrune time.Time
	lastMonth            time.Time
}

func NewEnforcer(deps Deps, limits config.FreeLimitsConfig, rules behaviour.Rules) *Enforcer {
	return &Enforcer{deps: deps, limits: limits, rules: rules, now: time.Now}
}

// Sample is one tick of the metrics loop; it looks at most every CapCheckEvery.
func (e *Enforcer) Sample(ctx context.Context) {
	now := e.now()
	if !e.lastCheck.IsZero() && now.Sub(e.lastCheck) < e.limits.CapCheckEvery {
		return
	}
	e.lastCheck = now
	month := freelimits.UTCMonth(now)
	changed := e.rolledOver(month)
	if e.recordNewCaps(ctx, now, month) {
		changed = true
	}
	e.notify(ctx, now, month)
	e.pruneIfDue(ctx, now, month)
	if changed {
		e.requestSweep()
	}
}

// rolledOver is true on the first look of a new month: last month's throttles must be lifted.
func (e *Enforcer) rolledOver(month time.Time) bool {
	previous := e.lastMonth
	e.lastMonth = month
	return !previous.IsZero() && !previous.Equal(month)
}

func (e *Enforcer) requestSweep() {
	if e.deps.OnChange != nil {
		e.deps.OnChange()
	}
}

// recordNewCaps stores every project over its allowance and answers whether any is new this month.
func (e *Enforcer) recordNewCaps(ctx context.Context, now, month time.Time) bool {
	projects, usage, ok := e.read(ctx, month)
	if !ok {
		return false
	}
	changed := false
	for id, project := range projects {
		allowance := e.limits.CapFor(domain.TierType(strings.ToUpper(project.Tier)))
		sent := usage[id]
		if allowance.MonthlyBytes <= 0 || allowance.ThrottleBitsPerSecond <= 0 || sent < float64(allowance.MonthlyBytes) {
			continue
		}
		record := Cap{
			ProjectID: id, ProjectName: project.ProjectName, OwnerID: project.OwnerID, OrgID: project.OrgID, Tier: project.Tier,
			Month: month, TxBytes: int64(sent), CapBytes: allowance.MonthlyBytes, ThrottleBps: allowance.ThrottleBitsPerSecond,
		}
		fresh, err := e.deps.Ledger.RecordCap(ctx, record)
		if err != nil {
			log.Printf("egress cap: record %s: %v", id, err)
			continue
		}
		changed = changed || fresh
		e.review(ctx, now, project, record)
	}
	return changed
}

func (e *Enforcer) read(ctx context.Context, month time.Time) (map[string]behaviour.Subject, map[string]float64, bool) {
	_, projects, err := e.deps.Directory.ReviewDirectory(ctx)
	if err != nil {
		log.Printf("egress cap: directory: %v", err)
		return nil, nil, false
	}
	usage, err := e.deps.Usage.MonthTxBytes(ctx, month)
	if err != nil {
		log.Printf("egress cap: usage: %v", err)
		return nil, nil, false
	}
	return projects, usage, true
}

// review puts the cap on the admin review list: one open row per owner, refreshed on every look.
func (e *Enforcer) review(ctx context.Context, now time.Time, project behaviour.Subject, c Cap) {
	percent := float64(c.TxBytes) / float64(c.CapBytes) * 100
	finding := behaviour.Finding{
		Subject: project, Signal: behaviour.SignalMonthlyEgressCap, Magnitude: percent,
		Evidence: map[string]float64{
			"txBytes": float64(c.TxBytes), "capBytes": float64(c.CapBytes), "percentOfCap": percent, "throttleBps": float64(c.ThrottleBps),
		},
	}
	if _, err := e.deps.Reviews.RecordFinding(ctx, finding, now, e.rules); err != nil {
		log.Printf("egress cap: review of %s: %v", c.ProjectID, err)
	}
}

// notify mails every owner not yet told this month; a failed mail is tried again on the next look.
func (e *Enforcer) notify(ctx context.Context, now, month time.Time) {
	if e.deps.Notifier == nil {
		return
	}
	pending, err := e.deps.Ledger.UnnotifiedCaps(ctx, month)
	if err != nil {
		log.Printf("egress cap: pending notices: %v", err)
		return
	}
	for _, c := range pending {
		notice := Notice{
			OwnerID: c.OwnerID, ProjectName: c.ProjectName, TxBytes: c.TxBytes, CapBytes: c.CapBytes,
			ThrottleBps: c.ThrottleBps, ResetsAt: month.AddDate(0, 1, 0),
		}
		if err := e.deps.Notifier.OverCap(ctx, notice); err != nil {
			log.Printf("egress cap: mail owner of %s: %v", c.ProjectID, err)
			continue
		}
		if err := e.deps.Ledger.MarkNotified(ctx, c.ProjectID, month, now); err != nil {
			log.Printf("egress cap: mark %s told: %v", c.ProjectID, err)
		}
	}
}

func (e *Enforcer) pruneIfDue(ctx context.Context, now, month time.Time) {
	if !e.lastPrune.IsZero() && now.Sub(e.lastPrune) < pruneEvery {
		return
	}
	e.lastPrune = now
	if err := e.deps.Ledger.PruneCaps(ctx, month.AddDate(0, -keepMonths, 0)); err != nil {
		log.Printf("egress cap: prune: %v", err)
	}
}
