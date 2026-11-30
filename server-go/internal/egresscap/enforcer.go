package egresscap

import (
	"context"
	"errors"
	"log"
	"sort"
	"strings"
	"sync/atomic"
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

// Cap is one owner passing its allowance in one month. The allowance belongs to the owner, not to a
// project: deleting and recreating a project gives no fresh one. ProjectID and ProjectName name the owner's
// first project, for people reading the review row.
type Cap struct {
	ProjectID, ProjectName, OwnerID, OrgID, Tier string
	// Month is the first instant of the calendar month, UTC.
	Month             time.Time
	TxBytes, CapBytes int64
	ThrottleBps       int64
	// Attempts and LastAttempt are the mail tries so far.
	Attempts    int
	LastAttempt time.Time
}

// Notice is what the owner is told.
type Notice struct {
	OwnerID, ProjectName string
	TxBytes, CapBytes    int64
	ThrottleBps          int64
	ResetsAt             time.Time
}

// Usage adds up the bytes each owner's apps sent in a month, from the meter. Deleted apps and projects count.
// Only traffic stamped with one of the tiers counts: paid-plan traffic must not use up a Free allowance.
type Usage interface {
	MonthTxBytesByOwner(ctx context.Context, month time.Time, tiers []string) (map[string]float64, error)
}

// Directory says who owns each live project and on what plan.
type Directory interface {
	ReviewDirectory(ctx context.Context) (apps []behaviour.Subject, projects map[string]behaviour.Subject, err error)
}

// Ledger keeps which owners are capped in which month. The resolver reads it to throttle every project of the owner.
type Ledger interface {
	// RecordCap stores the cap and answers whether it was new for the owner and month.
	RecordCap(ctx context.Context, c Cap) (bool, error)
	// UnnotifiedCaps lists the month's caps whose owner is neither mailed nor given up on.
	UnnotifiedCaps(ctx context.Context, month time.Time) ([]Cap, error)
	// RecordNoticeAttempt counts a mail try; sent marks the owner told, giveUp stops further tries.
	RecordNoticeAttempt(ctx context.Context, ownerID string, month, at time.Time, sent, giveUp bool) error
	PruneCaps(ctx context.Context, before time.Time) error
}

// Reviews is where the admin review list gets its rows.
type Reviews interface {
	RecordFinding(ctx context.Context, f behaviour.Finding, now time.Time, rules behaviour.Rules) (behaviour.Outcome, error)
}

// ErrNoAddress is a notifier's answer for an owner who has no email address: trying again cannot help.
var ErrNoAddress = errors.New("the owner has no email address")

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

	// async sends the mail off the caller's tick; notifying keeps it to one run at a time.
	async     bool
	notifying atomic.Bool
}

func NewEnforcer(deps Deps, limits config.FreeLimitsConfig, rules behaviour.Rules) *Enforcer {
	return &Enforcer{deps: deps, limits: limits, rules: rules, now: time.Now, async: true}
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
	e.sendNotices(ctx, now, month)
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

// recordNewCaps stores every owner over its allowance and answers whether any is new this month.
func (e *Enforcer) recordNewCaps(ctx context.Context, now, month time.Time) bool {
	projects, usage, ok := e.read(ctx, month)
	if !ok {
		return false
	}
	changed := false
	for _, owner := range e.owners(projects) {
		sent := usage[owner.OwnerID]
		if sent < float64(owner.allowance.MonthlyBytes) {
			continue
		}
		record := Cap{
			ProjectID: owner.ProjectID, ProjectName: owner.ProjectName, OwnerID: owner.OwnerID, OrgID: owner.OrgID, Tier: owner.Tier,
			Month: month, TxBytes: int64(sent), CapBytes: owner.allowance.MonthlyBytes, ThrottleBps: owner.allowance.ThrottleBitsPerSecond,
		}
		fresh, err := e.deps.Ledger.RecordCap(ctx, record)
		if err != nil {
			log.Printf("egress cap: record owner %s: %v", owner.OwnerID, err)
			continue
		}
		changed = changed || fresh
		e.review(ctx, now, owner.Subject, record)
	}
	return changed
}

// judged is an owner and the allowance it is held to.
type judged struct {
	behaviour.Subject
	allowance config.EgressCap
}

// owners picks, for each owner with a capped plan, the strictest allowance among its projects and
// names the owner by its first project. An unknown plan gets the Free cap, so it is never uncapped.
func (e *Enforcer) owners(projects map[string]behaviour.Subject) []judged {
	ids := make([]string, 0, len(projects))
	for id := range projects {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	byOwner := map[string]*judged{}
	var order []string
	for _, id := range ids {
		project := projects[id]
		allowance := e.limits.CapFor(domain.TierType(strings.ToUpper(project.Tier)))
		if allowance.MonthlyBytes <= 0 || allowance.ThrottleBitsPerSecond <= 0 {
			continue
		}
		current, seen := byOwner[project.OwnerID]
		if !seen {
			order = append(order, project.OwnerID)
			byOwner[project.OwnerID] = &judged{Subject: project, allowance: allowance}
		} else if allowance.MonthlyBytes < current.allowance.MonthlyBytes {
			current.allowance, current.Tier = allowance, project.Tier
		}
	}
	out := make([]judged, 0, len(order))
	for _, owner := range order {
		out = append(out, *byOwner[owner])
	}
	return out
}

// cappedTiers are the lower-case plan names that have a monthly cap.
func (e *Enforcer) cappedTiers() []string {
	var tiers []string
	for name, allowance := range map[domain.TierType]config.EgressCap{domain.Free: e.limits.FreeCap, domain.Standard: e.limits.StandardCap} {
		if allowance.MonthlyBytes > 0 && allowance.ThrottleBitsPerSecond > 0 {
			tiers = append(tiers, strings.ToLower(string(name)))
		}
	}
	sort.Strings(tiers)
	return tiers
}

func (e *Enforcer) read(ctx context.Context, month time.Time) (map[string]behaviour.Subject, map[string]float64, bool) {
	_, projects, err := e.deps.Directory.ReviewDirectory(ctx)
	if err != nil {
		log.Printf("egress cap: directory: %v", err)
		return nil, nil, false
	}
	usage, err := e.deps.Usage.MonthTxBytesByOwner(ctx, month, e.cappedTiers())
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

// sendNotices mails the owners off the sweep's tick, one run at a time, so a slow mail server never
// delays applying a throttle. The mail is retried from the ledger, so a run skipped here is not lost.
func (e *Enforcer) sendNotices(ctx context.Context, now, month time.Time) {
	if !e.async {
		e.notify(ctx, now, month)
		return
	}
	if !e.notifying.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer e.notifying.Store(false)
		e.notify(ctx, now, month)
	}()
}

// notify mails every owner not yet told this month. A failed mail is tried again after a wait that doubles,
// up to CapMailMaxAttempts; an owner with no address is not tried again.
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
		if !e.mailDue(c, now) {
			continue
		}
		notice := Notice{
			OwnerID: c.OwnerID, ProjectName: c.ProjectName, TxBytes: c.TxBytes, CapBytes: c.CapBytes,
			ThrottleBps: c.ThrottleBps, ResetsAt: month.AddDate(0, 1, 0),
		}
		err := e.deps.Notifier.OverCap(ctx, notice)
		if err != nil {
			log.Printf("egress cap: mail owner %s: %v", c.OwnerID, err)
		}
		giveUp := errors.Is(err, ErrNoAddress) || (err != nil && c.Attempts+1 >= e.limits.CapMailMaxAttempts)
		if rerr := e.deps.Ledger.RecordNoticeAttempt(ctx, c.OwnerID, month, now, err == nil, giveUp); rerr != nil {
			log.Printf("egress cap: record mail try for %s: %v", c.OwnerID, rerr)
		}
	}
}

// mailDue is whether the next try is allowed: the first at once, each next after double the last wait.
func (e *Enforcer) mailDue(c Cap, now time.Time) bool {
	if c.Attempts == 0 {
		return true
	}
	wait := e.limits.CapMailBackoff << (c.Attempts - 1)
	return !now.Before(c.LastAttempt.Add(wait))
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
