// Package dbguard bans an address by itself when it keeps failing to log in to
// one database or floods its public port with new connections (EXC-923). It
// reads the attack view, which names each series' database from stored cluster
// names only, and places its bans through the same service an administrator's
// go through. When it cannot read, it does nothing.
package dbguard

import (
	"context"
	"errors"
	"log"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// Reporter is what the detector reads: the attack view's counts for a window.
type Reporter interface {
	Report(ctx context.Context, window attackview.Window) (*attackview.Report, error)
}

// Banner is the blocked-address service of one database.
type Banner interface {
	Bans(ctx context.Context, projectID string) (service.DBBansView, error)
	AddBan(ctx context.Context, projectID string, ban domain.DBEndpointBan) (service.DBBansView, error)
}

// Auditor is the admin audit log.
type Auditor interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// Deps is what a Detector is built from.
type Deps struct {
	Reporter Reporter
	Banner   Banner
	Audit    Auditor
	Flags    features.Flags
	Settings config.DBGuardAutoSettings
	// Edge are our own public addresses, which are never banned.
	Edge []netip.Addr
	Now  func() time.Time
}

// Detector is one replica's detector. Its memory (which addresses were banned
// lately) is not shared: after a failover the next ban of a repeat offender is
// short again. Tick is called from one goroutine.
type Detector struct {
	reporter Reporter
	banner   Banner
	audit    Auditor
	flags    features.Flags
	settings config.DBGuardAutoSettings
	edge     []netip.Addr
	now      func() time.Time
	// banned is when each project and address was last banned; wouldBan is until
	// when a dry run has already said it would.
	banned   map[string]time.Time
	wouldBan map[string]time.Time
}

func New(deps Deps) *Detector {
	edge := make([]netip.Addr, 0, len(deps.Edge))
	for _, address := range deps.Edge {
		edge = append(edge, address.Unmap())
	}
	return &Detector{
		reporter: deps.Reporter, banner: deps.Banner, audit: deps.Audit, flags: deps.Flags,
		settings: deps.Settings, edge: edge, now: deps.Now,
		banned: map[string]time.Time{}, wouldBan: map[string]time.Time{},
	}
}

// TickResult says what one pass did.
type TickResult struct {
	Placed         int
	WouldPlace     int
	Errors         int
	Unattributed   int
	BreakerTripped bool
	Skipped        map[Skip]int
}

type candidate struct {
	projectID string
	address   string
	reason    domain.DBBanReason
	count     int64
}

// Tick reads the last window and bans what crossed a threshold. A failed read
// returns its error and acts on nothing.
func (d *Detector) Tick(ctx context.Context) (TickResult, error) {
	result := TickResult{Skipped: map[Skip]int{}}
	if !features.Enabled(ctx, d.flags, features.DBGuard) || !features.Enabled(ctx, d.flags, features.DBGuardAuto) {
		return result, nil
	}
	report, err := d.reporter.Report(ctx, attackview.WindowOf(d.settings.Window))
	if err != nil {
		return result, err
	}
	if report.Mode == attackview.ModeHostOnly {
		return result, nil
	}
	result.Unattributed = report.UnattributedSeries
	now := d.now()
	d.forget(now)
	found := d.candidates(report, &result)
	for i, entry := range found {
		if d.act(ctx, entry, now, len(found)-i, &result) == stop {
			break
		}
	}
	return result, nil
}

type step bool

const (
	carryOn step = false
	stop    step = true
)

// act handles one candidate; stop means the per-tick cap is reached.
func (d *Detector) act(ctx context.Context, entry candidate, now time.Time, remaining int, result *TickResult) step {
	address, err := netip.ParseAddr(entry.address)
	if err != nil {
		result.Skipped[SkipUnreachable]++
		return carryOn
	}
	address = address.Unmap()
	if skip := d.protectedBy(address); skip != "" {
		result.Skipped[skip]++
		return carryOn
	}
	key := entry.projectID + "|" + address.String()
	if d.dryRunSaid(key, now) {
		return carryOn
	}
	if skip := d.refusal(ctx, entry.projectID, address, result); skip != "" {
		result.Skipped[skip]++
		return carryOn
	}
	if result.Placed+result.WouldPlace >= d.settings.MaxPerTick {
		result.BreakerTripped = true
		d.record(ctx, AuditActionBreaker, entry.projectID, map[string]any{"cap": d.settings.MaxPerTick, "notActedOn": remaining, "outcome": outcomeRefused}, now)
		return stop
	}
	hours := d.hoursFor(key, now)
	ban, err := domain.NewAutoDBBan(entry.projectID, address, entry.reason, hours, d.noteFor(entry), now)
	if err != nil {
		result.Skipped[SkipUnreachable]++
		return carryOn
	}
	if d.settings.DryRun {
		d.wouldBan[key] = ban.ExpiresAt
		result.WouldPlace++
		d.record(ctx, AuditActionDryRun, entry.projectID, d.details(ban, entry, outcomeDryRun), now)
		return carryOn
	}
	d.place(ctx, ban, entry, key, now, result)
	return carryOn
}

// refusal says why this database takes no ban for the address, or "" when it does.
// An unreadable ban list counts as an error and refuses.
func (d *Detector) refusal(ctx context.Context, projectID string, address netip.Addr, result *TickResult) Skip {
	view, err := d.banner.Bans(ctx, projectID)
	if err != nil {
		result.Errors++
		log.Printf("automatic ban: reading the blocked addresses of project %s: %v", logsafe.Value(projectID), err)
		return SkipNotEnforced
	}
	cidr := netip.PrefixFrom(address, address.BitLen()).String()
	switch {
	case view.Mode != domain.DBBanModeEnforced:
		return SkipNotEnforced
	case !view.PublicEnabled:
		return SkipNotPublic
	case hasBan(view.Bans, cidr):
		return SkipAlreadyBanned
	}
	return ""
}

func hasBan(bans []domain.DBEndpointBan, cidr string) bool {
	for _, ban := range bans {
		if ban.CIDR == cidr {
			return true
		}
	}
	return false
}

func (d *Detector) place(ctx context.Context, ban domain.DBEndpointBan, entry candidate, key string, now time.Time, result *TickResult) {
	if _, err := d.banner.AddBan(ctx, ban.ProjectID, ban); err != nil {
		switch {
		case errors.Is(err, service.ErrProjectOperationRunning):
			result.Skipped[SkipBusy]++
		case errors.Is(err, domain.ErrDBBanLimit):
			result.Skipped[SkipListFull]++
		default:
			result.Errors++
			log.Printf("automatic ban: blocking an address of project %s: %v", logsafe.Value(ban.ProjectID), err)
		}
		return
	}
	d.banned[key] = now
	result.Placed++
	d.record(ctx, AuditActionBan, ban.ProjectID, d.details(ban, entry, outcomeSaved), now)
}

// hoursFor is the ban's length: the long one for an address banned from this
// database within the repeat window.
func (d *Detector) hoursFor(key string, now time.Time) int {
	last, seen := d.banned[key]
	if seen && now.Sub(last) <= time.Duration(d.settings.RepeatBanHours)*time.Hour {
		return d.settings.RepeatBanHours
	}
	return d.settings.BanHours
}

func (d *Detector) dryRunSaid(key string, now time.Time) bool {
	until, said := d.wouldBan[key]
	return said && now.Before(until)
}

// forget drops memory that can no longer matter.
func (d *Detector) forget(now time.Time) {
	keep := time.Duration(d.settings.RepeatBanHours) * time.Hour
	for key, at := range d.banned {
		if now.Sub(at) > keep {
			delete(d.banned, key)
		}
	}
	for key, until := range d.wouldBan {
		if !now.Before(until) {
			delete(d.wouldBan, key)
		}
	}
}
