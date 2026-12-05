// Package dbguard bans an address by itself when it keeps failing to log in to
// one database or floods its public port with new connections (EXC-923). It
// reads the attack view, which names each series' database from stored cluster
// names only, and places its bans through the same service an administrator's
// go through. When it cannot read, it does nothing.
package dbguard

import (
	"context"
	"errors"
	"fmt"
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

var errNoNodes = errors.New("no source of node addresses: nothing can be banned safely")

// Reporter is what the detector reads: the attack view's counts for a window.
type Reporter interface {
	ReportFor(ctx context.Context, span time.Duration) (*attackview.Report, error)
}

// History says whether an automatic ban was placed lately; the audit log keeps it across restarts.
type History interface {
	AutoBannedSince(ctx context.Context, projectID, cidr string, since time.Time) (bool, error)
}

// Nodes are the cluster's own node addresses, which are never banned.
type Nodes interface {
	NodeAddresses(ctx context.Context) ([]netip.Addr, error)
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
	History  History
	Nodes    Nodes
	Flags    features.Flags
	Settings config.DBGuardAutoSettings
	// Edge are our own public addresses, which are never banned.
	Edge []netip.Addr
	Now  func() time.Time
}

// Detector is one replica's detector. What it remembers is the audit log's, so
// a restart or a failover forgets nothing. Tick is called from one goroutine.
type Detector struct {
	reporter Reporter
	banner   Banner
	audit    Auditor
	history  History
	nodes    Nodes
	flags    features.Flags
	settings config.DBGuardAutoSettings
	edge     []netip.Addr
	now      func() time.Time
	// wouldBan is until when a dry run has already said it would ban.
	wouldBan map[string]time.Time
	// ownNodes are this pass's node addresses.
	ownNodes []netip.Addr
}

func New(deps Deps) *Detector {
	edge := make([]netip.Addr, 0, len(deps.Edge))
	for _, address := range deps.Edge {
		edge = append(edge, address.Unmap())
	}
	return &Detector{
		reporter: deps.Reporter, banner: deps.Banner, audit: deps.Audit, history: deps.History, nodes: deps.Nodes, flags: deps.Flags,
		settings: deps.Settings, edge: edge, now: deps.Now,
		wouldBan: map[string]time.Time{},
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
	if err := d.readNodes(ctx); err != nil {
		return result, err
	}
	report, err := d.reporter.ReportFor(ctx, d.settings.Window)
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
	hours := d.hoursFor(ctx, entry.projectID, address, now)
	ban, err := domain.NewAutoDBBan(entry.projectID, address, entry.reason, hours, d.noteFor(entry), now)
	if err != nil {
		result.Skipped[SkipUnreachable]++
		return carryOn
	}
	if d.settings.DryRun || (entry.reason == domain.DBBanReasonConnectionFlood && !d.settings.ConnEnforce) {
		d.wouldBan[key] = ban.ExpiresAt
		result.WouldPlace++
		d.record(ctx, AuditActionDryRun, entry.projectID, d.details(ban, entry, outcomeDryRun), now)
		return carryOn
	}
	d.place(ctx, ban, entry, now, result)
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

func (d *Detector) place(ctx context.Context, ban domain.DBEndpointBan, entry candidate, now time.Time, result *TickResult) {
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
	result.Placed++
	d.record(ctx, AuditActionBan, ban.ProjectID, d.details(ban, entry, outcomeSaved), now)
}

// hoursFor is the ban's length: the long one for an address the audit log shows
// banned from this database within the repeat window. A log that cannot be read
// gives the short ban, which is the lesser one.
func (d *Detector) hoursFor(ctx context.Context, projectID string, address netip.Addr, now time.Time) int {
	if d.history == nil {
		return d.settings.BanHours
	}
	cidr := netip.PrefixFrom(address, address.BitLen()).String()
	since := now.Add(-time.Duration(d.settings.RepeatBanHours) * time.Hour)
	repeat, err := d.history.AutoBannedSince(ctx, projectID, cidr, since)
	if err != nil {
		log.Printf("automatic ban: history of project %s: %v", logsafe.Value(projectID), err)
	}
	if repeat && err == nil {
		return d.settings.RepeatBanHours
	}
	return d.settings.BanHours
}

// readNodes refreshes our own node addresses; a pass that cannot read them bans nobody.
func (d *Detector) readNodes(ctx context.Context) error {
	if d.nodes == nil {
		return errNoNodes
	}
	addresses, err := d.nodes.NodeAddresses(ctx)
	if err != nil {
		return fmt.Errorf("node addresses: %w", err)
	}
	d.ownNodes = d.ownNodes[:0]
	for _, address := range addresses {
		d.ownNodes = append(d.ownNodes, address.Unmap())
	}
	return nil
}

func (d *Detector) dryRunSaid(key string, now time.Time) bool {
	until, said := d.wouldBan[key]
	return said && now.Before(until)
}

// forget drops memory that can no longer matter.
// forget drops dry-run memory that has lapsed.
func (d *Detector) forget(now time.Time) {
	for key, until := range d.wouldBan {
		if !now.Before(until) {
			delete(d.wouldBan, key)
		}
	}
}
