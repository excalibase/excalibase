package dbguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
)

var tickAt = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)

const (
	attacker  = "203.0.113.50"
	attacker2 = "203.0.113.51"
	projectA  = "p-aaa"
	projectB  = "p-bbb"
)

type fakeReporter struct {
	report *attackview.Report
	err    error
	calls  int
	span   time.Duration
}

func (f *fakeReporter) ReportFor(_ context.Context, span time.Duration) (*attackview.Report, error) {
	f.calls++
	f.span = span
	return f.report, f.err
}

type fakeBanner struct {
	views    map[string]service.DBBansView
	viewErr  error
	addErr   map[string]error
	added    []domain.DBEndpointBan
	readFrom []string
}

func (f *fakeBanner) Bans(_ context.Context, projectID string) (service.DBBansView, error) {
	f.readFrom = append(f.readFrom, projectID)
	if f.viewErr != nil {
		return service.DBBansView{}, f.viewErr
	}
	view, ok := f.views[projectID]
	if !ok {
		view = service.DBBansView{ProjectID: projectID, Mode: domain.DBBanModeEnforced, PublicEnabled: true}
	}
	return view, nil
}

func (f *fakeBanner) AddBan(_ context.Context, projectID string, ban domain.DBEndpointBan) (service.DBBansView, error) {
	if err := f.addErr[projectID]; err != nil {
		return service.DBBansView{}, err
	}
	f.added = append(f.added, ban)
	return service.DBBansView{}, nil
}

type fakeAudit struct {
	entries      []domain.AuditEntry
	err          error
	historyErr   error
	historyAsked int
}

func (f *fakeAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	f.entries = append(f.entries, *entry)
	return f.err
}

// AutoBannedSince answers from what was audited, as the store answers from the log.
func (f *fakeAudit) AutoBannedSince(_ context.Context, projectID, cidr string, since time.Time) (bool, error) {
	f.historyAsked++
	if f.historyErr != nil {
		return true, f.historyErr
	}
	for _, entry := range f.entries {
		if entry.Action == domain.AuditActionDBBanAuto && entry.ProjectID == projectID && entry.Timestamp.After(since) &&
			strings.Contains(entry.Details, `"cidr":"`+cidr+`"`) {
			return true, nil
		}
	}
	return false, nil
}

type fakeNodes struct {
	addresses []netip.Addr
	err       error
}

func (f *fakeNodes) NodeAddresses(context.Context) ([]netip.Addr, error) { return f.addresses, f.err }

func (f *fakeAudit) actions() []string {
	var actions []string
	for _, entry := range f.entries {
		actions = append(actions, entry.Action)
	}
	return actions
}

type rig struct {
	reporter *fakeReporter
	banner   *fakeBanner
	audit    *fakeAudit
	nodes    *fakeNodes
	detector *Detector
	now      time.Time
}

func settings() config.DBGuardAutoSettings {
	return config.DBGuardAutoSettings{
		Interval: time.Minute, Window: 5 * time.Minute, LoginThreshold: 20, ConnThreshold: 600,
		BanHours: 1, RepeatBanHours: 24, MaxPerTick: 10, DryRun: false, ConnEnforce: true,
	}
}

func database(projectID string, sources ...attackview.Source) attackview.DatabaseView {
	return attackview.DatabaseView{ProjectID: projectID, Name: projectID, Sources: sources}
}

func reportOf(databases ...attackview.DatabaseView) *attackview.Report {
	return &attackview.Report{Mode: attackview.ModeCluster, Databases: databases, Sources: attackview.SourceStatus{HubbleFlows: true}}
}

func newRig(t *testing.T, report *attackview.Report, adjust ...func(*config.DBGuardAutoSettings)) *rig {
	t.Helper()
	cfg := settings()
	for _, change := range adjust {
		change(&cfg)
	}
	r := &rig{reporter: &fakeReporter{report: report}, banner: &fakeBanner{addErr: map[string]error{}}, audit: &fakeAudit{}, nodes: &fakeNodes{}, now: tickAt}
	r.detector = r.newDetector(cfg)
	return r
}

func (r *rig) newDetector(cfg config.DBGuardAutoSettings) *Detector {
	return New(Deps{
		Reporter: r.reporter, Banner: r.banner, Audit: r.audit, History: r.audit, Nodes: r.nodes, Settings: cfg,
		Flags: features.NewStatic(features.DBGuard, features.DBGuardAuto),
		Edge:  []netip.Addr{netip.MustParseAddr("198.51.100.7")},
		Now:   func() time.Time { return r.now },
	})
}

func (r *rig) tick(t *testing.T) TickResult {
	t.Helper()
	result, err := r.detector.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	return result
}

func logins(address string, n int64) attackview.Source {
	return attackview.Source{Address: address, FailedLogins: n}
}

func syns(address string, n int64) attackview.Source {
	return attackview.Source{Address: address, SynFlows: n}
}

func TestTick_BansAnAddressOverTheLoginThreshold(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 20))))
	result := r.tick(t)
	if result.Placed != 1 || len(r.banner.added) != 1 {
		t.Fatalf("placed %d, added %v", result.Placed, r.banner.added)
	}
	ban := r.banner.added[0]
	if ban.ProjectID != projectA || ban.CIDR != attacker+"/32" || ban.Reason != domain.DBBanReasonFailedLogins ||
		ban.Origin != domain.DBBanOriginAuto || ban.CreatedBy != domain.DBBanAutoActor || !ban.ExpiresAt.Equal(tickAt.Add(time.Hour)) {
		t.Fatalf("ban = %+v", ban)
	}
	if r.reporter.span != 5*time.Minute {
		t.Fatalf("read span %v", r.reporter.span)
	}
}

func TestTick_BelowEachThresholdBansNobody(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 19), syns(attacker2, 599))))
	if result := r.tick(t); result.Placed != 0 || len(r.banner.added) != 0 || len(r.audit.entries) != 0 {
		t.Fatalf("result %+v, added %v, audit %v", result, r.banner.added, r.audit.actions())
	}
}

func TestTick_AFloodOfConnectionsBansWithItsOwnReason(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, syns(attacker, 600))))
	r.tick(t)
	if len(r.banner.added) != 1 || r.banner.added[0].Reason != domain.DBBanReasonConnectionFlood {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_LoginsWinWhenBothRulesTrip(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, attackview.Source{Address: attacker, FailedLogins: 50, SynFlows: 900})))
	r.tick(t)
	if len(r.banner.added) != 1 || r.banner.added[0].Reason != domain.DBBanReasonFailedLogins {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_DocumentDBIsBannedOnConnectionsOnly(t *testing.T) {
	doc := database(projectA, logins(attacker, 500), syns(attacker2, 700))
	doc.DocumentDB = true
	r := newRig(t, reportOf(doc))
	r.tick(t)
	if len(r.banner.added) != 1 || r.banner.added[0].CIDR != attacker2+"/32" || r.banner.added[0].Reason != domain.DBBanReasonConnectionFlood {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_TheSameAddressInTwoDatabasesIsTwoBans(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 30)), database(projectB, logins(attacker, 30))))
	r.tick(t)
	if len(r.banner.added) != 2 || r.banner.added[0].ProjectID == r.banner.added[1].ProjectID {
		t.Fatalf("added %+v: a ban is one database's", r.banner.added)
	}
}

func TestTick_SkipsWhatMayNeverBeBanned(t *testing.T) {
	protected := []string{
		"198.51.100.7",    // our own edge
		"10.1.2.3",        // private
		"100.64.0.9",      // carrier-grade NAT
		"fd00::1",         // unique local
		"127.0.0.1",       // loopback
		"173.245.48.10",   // Cloudflare v4
		"2606:4700::1111", // Cloudflare v6
		"192.0.2.77",      // configured by the operator
		"2001:db8:5::1",   // configured by the operator
	}
	var sources []attackview.Source
	for _, address := range protected {
		sources = append(sources, logins(address, 99))
	}
	r := newRig(t, reportOf(database(projectA, sources...)), func(cfg *config.DBGuardAutoSettings) {
		cfg.Protected = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8:5::/48")}
	})
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Skipped[SkipProtected]+result.Skipped[SkipUnreachable] != len(protected) {
		t.Fatalf("added %+v, skipped %v", r.banner.added, result.Skipped)
	}
}

func TestTick_AnIPv4MappedAddressIsJudgedAsItsIPv4Form(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins("::ffff:198.51.100.7", 99))))
	r.tick(t)
	if len(r.banner.added) != 0 {
		t.Fatalf("our edge was banned through its mapped form: %+v", r.banner.added)
	}
}

func TestTick_OwnersAllowListWinsAndNothingIsStored(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
	r.banner.views = map[string]service.DBBansView{projectA: {ProjectID: projectA, Mode: domain.DBBanModeStored, PublicEnabled: true}}
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Skipped[SkipNotEnforced] != 1 {
		t.Fatalf("added %+v, skipped %v", r.banner.added, result.Skipped)
	}
}

func TestTick_SkipsAHostOnlyOrNonPublicDatabase(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99)), database(projectB, logins(attacker, 99))))
	r.banner.views = map[string]service.DBBansView{
		projectA: {ProjectID: projectA, Mode: domain.DBBanModeHostOnly},
		projectB: {ProjectID: projectB, Mode: domain.DBBanModeEnforced, PublicEnabled: false},
	}
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Skipped[SkipNotEnforced] != 1 || result.Skipped[SkipNotPublic] != 1 {
		t.Fatalf("added %+v, skipped %v", r.banner.added, result.Skipped)
	}
}

func TestTick_AnAddressAlreadyBannedIsLeftAlone(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
	r.banner.views = map[string]service.DBBansView{projectA: {
		ProjectID: projectA, Mode: domain.DBBanModeEnforced, PublicEnabled: true,
		Bans: []domain.DBEndpointBan{{CIDR: attacker + "/32"}},
	}}
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Skipped[SkipAlreadyBanned] != 1 || len(r.audit.entries) != 0 {
		t.Fatalf("added %+v, skipped %v, audit %v", r.banner.added, result.Skipped, r.audit.actions())
	}
}

func TestTick_AReadFailureBansNobodyAndWritesNothing(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
	r.reporter.err = attackview.ErrSourceFailed
	if _, err := r.detector.Tick(context.Background()); !errors.Is(err, attackview.ErrSourceFailed) {
		t.Fatalf("err = %v", err)
	}
	if len(r.banner.added) != 0 || len(r.banner.readFrom) != 0 || len(r.audit.entries) != 0 {
		t.Fatalf("a failed read acted: %+v %v %v", r.banner.added, r.banner.readFrom, r.audit.actions())
	}
}

func TestTick_NoDataSourceBansNobody(t *testing.T) {
	r := newRig(t, nil)
	r.reporter.err = attackview.ErrNoDataSource
	if _, err := r.detector.Tick(context.Background()); err == nil {
		t.Fatal("a missing data source must surface")
	}
	if len(r.banner.added) != 0 {
		t.Fatal("banned without data")
	}
}

func TestTick_SilentHubbleSkipsTheConnectionRuleOnly(t *testing.T) {
	report := reportOf(database(projectA, syns(attacker, 900), logins(attacker2, 30)))
	report.Sources.HubbleFlows = false
	r := newRig(t, report)
	r.tick(t)
	if len(r.banner.added) != 1 || r.banner.added[0].CIDR != attacker2+"/32" {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_AHostOnlyReportIsNoWork(t *testing.T) {
	r := newRig(t, &attackview.Report{Mode: attackview.ModeHostOnly, Databases: []attackview.DatabaseView{database(projectA, logins(attacker, 99))}})
	if result := r.tick(t); result.Placed != 0 || len(r.banner.readFrom) != 0 {
		t.Fatalf("result %+v", result)
	}
}

func TestTick_CountsWhatItCouldNotMapToADatabase(t *testing.T) {
	report := reportOf(database(projectA, logins(attacker, 30)))
	report.UnattributedSeries = 4
	r := newRig(t, report)
	if result := r.tick(t); result.Unattributed != 4 || result.Placed != 1 {
		t.Fatalf("result %+v", result)
	}
}

func TestTick_AnUnreadableAddressInTheReportIsSkipped(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins("not-an-ip", 99))))
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Skipped[SkipUnreachable] != 1 {
		t.Fatalf("added %+v, skipped %v", r.banner.added, result.Skipped)
	}
}

func TestTick_FlagsOffReadAndDoNothing(t *testing.T) {
	for name, on := range map[string][]features.Feature{
		"auto off":  {features.DBGuard},
		"guard off": {features.DBGuardAuto},
		"both off":  nil,
	} {
		r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
		r.detector.flags = features.NewStatic(on...)
		result, err := r.detector.Tick(context.Background())
		if err != nil || result.Placed != 0 || r.reporter.calls != 0 || len(r.banner.added) != 0 {
			t.Errorf("%s: result %+v, err %v, reads %d, added %v", name, result, err, r.reporter.calls, r.banner.added)
		}
	}
}

func TestTick_DryRunAuditsWhatItWouldDoAndPlacesNothing(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 30))), func(cfg *config.DBGuardAutoSettings) { cfg.DryRun = true })
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.WouldPlace != 1 || result.Placed != 0 {
		t.Fatalf("result %+v, added %v", result, r.banner.added)
	}
	if got := r.audit.actions(); len(got) != 1 || got[0] != AuditActionDryRun {
		t.Fatalf("audit %v", got)
	}
	r.now = r.now.Add(time.Minute)
	r.tick(t)
	if len(r.audit.entries) != 1 {
		t.Fatalf("the same would-be ban was audited again a minute later: %v", r.audit.actions())
	}
	r.now = r.now.Add(time.Hour)
	r.tick(t)
	if len(r.audit.entries) != 2 {
		t.Fatalf("a would-be ban that outlives its hour must be said again: %v", r.audit.actions())
	}
}

func TestTick_ABanIsAuditedWithCountsAndNoLogText(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.tick(t)
	if len(r.audit.entries) != 1 {
		t.Fatalf("audit %v", r.audit.actions())
	}
	entry := r.audit.entries[0]
	if entry.Action != AuditActionBan || entry.UserID != domain.DBBanAutoActor || entry.ProjectID != projectA || entry.Resource != "db_endpoint" || entry.Timestamp == nil {
		t.Fatalf("entry %+v", entry)
	}
	var details map[string]any
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cidr", "reason", "count", "windowSeconds", "expiresAt", "outcome"} {
		if _, ok := details[key]; !ok {
			t.Errorf("details lack %q: %v", key, details)
		}
	}
	if len(details) != 6 || details["count"].(float64) != 31 || strings.Contains(entry.Details, "password") {
		t.Fatalf("details %v", details)
	}
}

func TestTick_AFailedBanIsNotAuditedAsPlaced(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.banner.addErr[projectA] = errors.New("render failed")
	result := r.tick(t)
	if result.Placed != 0 || result.Errors != 1 || len(r.audit.entries) != 0 {
		t.Fatalf("result %+v, audit %v", result, r.audit.actions())
	}
}

func TestTick_ABusyOrFullProjectIsSkippedNotFailed(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31)), database(projectB, logins(attacker, 31))))
	r.banner.addErr[projectA] = service.ErrProjectOperationRunning
	r.banner.addErr[projectB] = domain.ErrDBBanLimit
	result := r.tick(t)
	if result.Errors != 0 || result.Skipped[SkipBusy] != 1 || result.Skipped[SkipListFull] != 1 {
		t.Fatalf("result %+v", result)
	}
}

func TestTick_ABusyProjectIsTriedAgainNextTick(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.banner.addErr[projectA] = service.ErrProjectOperationRunning
	r.tick(t)
	delete(r.banner.addErr, projectA)
	r.now = r.now.Add(time.Minute)
	r.tick(t)
	if len(r.banner.added) != 1 {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_AnAuditFailureDoesNotUndoOrStopTheBan(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31), logins(attacker2, 31))))
	r.audit.err = errors.New("audit store down")
	if result := r.tick(t); result.Placed != 2 {
		t.Fatalf("result %+v", result)
	}
}

func TestTick_ABreakerStopsAtTheCapAndSaysSo(t *testing.T) {
	var sources []attackview.Source
	for i := 1; i <= 5; i++ {
		sources = append(sources, logins("203.0.113."+string(rune('0'+i)), int64(100+i)))
	}
	r := newRig(t, reportOf(database(projectA, sources...)), func(cfg *config.DBGuardAutoSettings) { cfg.MaxPerTick = 3 })
	result := r.tick(t)
	if result.Placed != 3 || !result.BreakerTripped || len(r.banner.added) != 3 {
		t.Fatalf("result %+v, added %d", result, len(r.banner.added))
	}
	if r.banner.added[0].CIDR != "203.0.113.5/32" {
		t.Fatalf("the worst offenders go first, got %s", r.banner.added[0].CIDR)
	}
	actions := r.audit.actions()
	if actions[len(actions)-1] != AuditActionBreaker {
		t.Fatalf("audit %v", actions)
	}
}

func TestTick_ARepeatOffenderWithinADayGetsTheLongBan(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.tick(t)
	r.now = r.now.Add(2 * time.Hour)
	r.tick(t)
	if len(r.banner.added) != 2 || !r.banner.added[1].ExpiresAt.Equal(r.now.Add(24*time.Hour)) {
		t.Fatalf("added %+v", r.banner.added)
	}
	r.now = r.now.Add(25 * time.Hour)
	r.tick(t)
	if !r.banner.added[2].ExpiresAt.Equal(r.now.Add(time.Hour)) {
		t.Fatalf("after a quiet day the ban is short again: %+v", r.banner.added[2])
	}
}

func TestTick_ARepeatOffenderIsRememberedAcrossARestart(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.tick(t)
	r.now = r.now.Add(2 * time.Hour)
	r.detector = r.newDetector(settings())
	r.tick(t)
	if len(r.banner.added) != 2 || !r.banner.added[1].ExpiresAt.Equal(r.now.Add(24*time.Hour)) {
		t.Fatalf("a new detector forgot the first ban: %+v", r.banner.added)
	}
}

func TestTick_AWouldBeBanIsNoHistory(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))), func(cfg *config.DBGuardAutoSettings) { cfg.DryRun = true })
	r.tick(t)
	r.now = r.now.Add(2 * time.Hour)
	r.detector = r.newDetector(func() config.DBGuardAutoSettings { cfg := settings(); return cfg }())
	r.tick(t)
	if !r.banner.added[0].ExpiresAt.Equal(r.now.Add(time.Hour)) {
		t.Fatalf("a dry run counted as an earlier ban: %+v", r.banner.added[0])
	}
}

func TestTick_AnUnreadableHistoryGivesTheShortBan(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.audit.historyErr = errors.New("audit store down")
	r.tick(t)
	if len(r.banner.added) != 1 || !r.banner.added[0].ExpiresAt.Equal(tickAt.Add(time.Hour)) {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_RepeatIsPerDatabase(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 31))))
	r.tick(t)
	r.reporter.report = reportOf(database(projectB, logins(attacker, 31)))
	r.tick(t)
	if !r.banner.added[1].ExpiresAt.Equal(tickAt.Add(time.Hour)) {
		t.Fatalf("another database's history lengthened this ban: %+v", r.banner.added[1])
	}
}
func TestTick_AMappedAddressOfAnAttackerIsBannedInItsIPv4Form(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins("::ffff:"+attacker, 99))))
	r.tick(t)
	if len(r.banner.added) != 1 || r.banner.added[0].CIDR != attacker+"/32" {
		t.Fatalf("added %+v", r.banner.added)
	}
}

func TestTick_AnUnreadableBanListIsAnErrorAndBansNobody(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
	r.banner.viewErr = errors.New("store down")
	result := r.tick(t)
	if result.Errors != 1 || len(r.banner.added) != 0 || len(r.audit.entries) != 0 {
		t.Fatalf("result %+v, added %v", result, r.banner.added)
	}
}

func TestTick_AFloodIsNeverPlacedWhileConnectionBansAreNotEnforced(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, syns(attacker, 900), logins(attacker2, 31))), func(cfg *config.DBGuardAutoSettings) { cfg.ConnEnforce = false })
	result := r.tick(t)
	if result.Placed != 1 || result.WouldPlace != 1 || len(r.banner.added) != 1 || r.banner.added[0].CIDR != attacker2+"/32" {
		t.Fatalf("result %+v, added %+v", result, r.banner.added)
	}
	var dry []domain.AuditEntry
	for _, entry := range r.audit.entries {
		if entry.Action == AuditActionDryRun {
			dry = append(dry, entry)
		}
	}
	if len(dry) != 1 || !strings.Contains(dry[0].Details, domain.DBBanReasonConnectionFlood.String()) {
		t.Fatalf("the flood must be audited as a would-be ban: %v", r.audit.actions())
	}
}

func TestTick_ADryRunBreakerCountsWouldBeBansToo(t *testing.T) {
	var sources []attackview.Source
	for i := 1; i <= 5; i++ {
		sources = append(sources, logins("203.0.113."+string(rune('0'+i)), int64(100+i)))
	}
	r := newRig(t, reportOf(database(projectA, sources...)), func(cfg *config.DBGuardAutoSettings) { cfg.MaxPerTick = 3; cfg.DryRun = true })
	result := r.tick(t)
	if result.WouldPlace != 3 || !result.BreakerTripped || len(r.banner.added) != 0 {
		t.Fatalf("result %+v", result)
	}
}

func TestTick_OurOwnNodesAreNeverBanned(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99), logins("2001:db8:9::1", 99))))
	r.nodes.addresses = []netip.Addr{netip.MustParseAddr(attacker), netip.MustParseAddr("2001:db8:9::1")}
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Skipped[SkipProtected] != 2 {
		t.Fatalf("added %+v, skipped %v", r.banner.added, result.Skipped)
	}
}

func TestTick_NodesAreReadAgainEveryPass(t *testing.T) {
	r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
	r.nodes.addresses = []netip.Addr{netip.MustParseAddr(attacker)}
	r.tick(t)
	r.nodes.addresses = nil
	r.tick(t)
	if len(r.banner.added) != 1 {
		t.Fatalf("a node that left the cluster stayed protected: %+v", r.banner.added)
	}
}

func TestTick_NoNodeAddressesMeansNoBan(t *testing.T) {
	for name, nodes := range map[string]*fakeNodes{"unreadable": {err: errors.New("api down")}, "no source": nil} {
		r := newRig(t, reportOf(database(projectA, logins(attacker, 99))))
		if nodes == nil {
			r.detector.nodes = nil
		} else {
			r.nodes.err = nodes.err
		}
		if _, err := r.detector.Tick(context.Background()); err == nil {
			t.Errorf("%s: the pass must say it could not run", name)
		}
		if len(r.banner.added) != 0 || r.reporter.calls != 0 {
			t.Errorf("%s: banned %v after reading %d times", name, r.banner.added, r.reporter.calls)
		}
	}
}
