//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

type analyticsPerson struct {
	id, email, role, kind string
	verified, suspended   bool
	project               bool
	signedUp              time.Duration
}

func analyticsFixture(t *testing.T, people []analyticsPerson) (*Store, *AdminConsole) {
	t.Helper()
	store := testStore(t)
	for _, person := range people {
		seedAnalyticsPerson(t, store, person)
	}
	return store, store.AdminConsole()
}

func seedAnalyticsPerson(t *testing.T, store *Store, person analyticsPerson) {
	t.Helper()
	ctx := context.Background()
	user := domain.User{ID: person.id, Username: person.id, Email: person.email, Role: person.role, Active: true, Kind: person.kind}
	if person.verified {
		verifiedAt := time.Now()
		user.EmailVerifiedAt = &verifiedAt
	}
	user.PasswordHash = testutil.FixturePasswordHash()
	if err := store.CreateUser(ctx, &user); err != nil {
		t.Fatalf("create %s: %v", person.id, err)
	}
	mustExec(t, store, `UPDATE users SET created_at = $2 WHERE id = $1`, person.id, time.Now().Add(-person.signedUp))
	if person.suspended {
		mustExec(t, store, `INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'proxy')`, person.id, person.email)
	}
	if person.project {
		mustExec(t, store, `INSERT INTO orgs (id, name, slug, owner_id) VALUES ($1, $1, $1, $1)`, person.id)
		mustExec(t, store,
			`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
			 VALUES ('p-'||$1, $1, '', 'ACTIVE', $1, 'ns-'||$1, '1Gi', FALSE, NOW())`, person.id)
	}
}

func mustExec(t *testing.T, store *Store, query string, args ...any) {
	t.Helper()
	if _, err := store.seed().ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func logRefusal(t *testing.T, store *Store, userID, action string, ago time.Duration) {
	t.Helper()
	at := time.Now().Add(-ago)
	entry := &domain.AuditEntry{UserID: userID, Action: action, Resource: "app", ProjectID: "p-" + userID, Details: "surface=create image=x", Timestamp: &at}
	if err := store.LogAudit(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
}

const day = 24 * time.Hour

var analyticsPeople = []analyticsPerson{
	{id: "kept", email: "kept@gmail.com", role: "user", kind: "human", verified: true, project: true, signedUp: 2 * day},
	{id: "spam1", email: "a@spam.test", role: "user", kind: "human", suspended: true, signedUp: day},
	{id: "spam2", email: "b@spam.test", role: "user", kind: "human", suspended: true, signedUp: day},
	{id: "tried", email: "t@gmail.com", role: "user", kind: "human", verified: true, project: true, signedUp: 3 * day},
	{id: "old", email: "o@gmail.com", role: "user", kind: "human", verified: true, signedUp: 60 * day},
	{id: "staff", email: "s@gmail.com", role: "platform_admin", kind: "human", verified: true, signedUp: day},
	{id: "svc", email: "svc@gmail.com", role: "user", kind: "service", signedUp: day},
}

func TestUserAnalyticsCountsCustomersOfTheWindowOnly(t *testing.T) {
	store, console := analyticsFixture(t, analyticsPeople)
	logRefusal(t, store, "tried", abuse.AuditActionProxyRefused, day)

	got, err := console.UserAnalytics(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if got.Signups != 4 || got.Suspended != 2 {
		t.Fatalf("signups %d suspended %d, want 4 and 2 (staff, service and the 60-day-old account are left out)", got.Signups, got.Suspended)
	}
	if len(got.PerDay) != 30 {
		t.Fatalf("per day has %d entries, want 30 with the empty days present", len(got.PerDay))
	}
	var total, flagged int
	for _, entry := range got.PerDay {
		total, flagged = total+entry.Total, flagged+entry.Flagged
	}
	if total != 4 || flagged != 2 {
		t.Fatalf("per day adds up to %d with %d suspended, want 4 and 2", total, flagged)
	}
	want := map[string]int{"Signed up": 4, "Verified email": 2, "Created a project": 2, "Never refused": 3}
	for _, step := range got.Funnel {
		if step.Count != want[step.Label] {
			t.Errorf("funnel %q = %d, want %d", step.Label, step.Count, want[step.Label])
		}
	}
	wantDomains := []adminconsole.DomainStat{{Domain: "gmail.com", Accounts: 2}, {Domain: "spam.test", Accounts: 2, Suspended: 2}}
	if len(got.Domains) != 2 || got.Domains[0] != wantDomains[0] || got.Domains[1] != wantDomains[1] {
		t.Fatalf("domains = %+v, want %+v", got.Domains, wantDomains)
	}
}

func TestAbuseAnalyticsSplitsRefusalsAndFindsTheStillActive(t *testing.T) {
	store, console := analyticsFixture(t, analyticsPeople)
	logRefusal(t, store, "tried", abuse.AuditActionProxyRefused, day)
	logRefusal(t, store, "tried", abuse.AuditActionProxyRefused, day+time.Hour)
	logRefusal(t, store, "kept", abuse.AuditActionRegistryRefused, 2*day)
	logRefusal(t, store, "spam1", abuse.AuditActionProxyRefused, day)
	logRefusal(t, store, "staff", abuse.AuditActionProxyRefused, day)
	logRefusal(t, store, "old", abuse.AuditActionProxyRefused, 45*day)

	got, err := console.AbuseAnalytics(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if got.ProxyRefusals != 3 || got.RegistryRefusals != 1 || got.RefusedUsers != 3 || got.RefusedStillActive != 2 || got.Suspended != 2 {
		t.Fatalf("abuse = %+v, want 3 proxy, 1 registry, 3 users of whom 2 still active, 2 suspended", got)
	}
	if len(got.PerDay) != 30 {
		t.Fatalf("per day has %d entries, want 30", len(got.PerDay))
	}
	if len(got.Latest) != 4 || got.Latest[0].Email == "" {
		t.Fatalf("latest = %+v, want the 4 refusals of customers in the window, newest first", got.Latest)
	}
	for _, brief := range got.Latest {
		if brief.UserID == "spam1" && !brief.Suspended {
			t.Fatalf("a refusal by a suspended account must say so: %+v", brief)
		}
	}
}

func TestTrafficAnalyticsSumsEachProjectsDailyPeak(t *testing.T) {
	store, console := analyticsFixture(t, nil)
	ctx := context.Background()
	// Pinned to midday of a UTC day so a run just after midnight cannot split
	// the samples of one day across two days.
	midday := time.Now().UTC().Truncate(day).Add(-day).Add(12 * time.Hour)
	for _, sample := range []struct {
		project string
		at      time.Time
		active  int
	}{{"p1", midday, 10}, {"p1", midday.Add(-time.Hour), 14}, {"p2", midday, 6}, {"p2", midday.Add(-9 * day), 99}} {
		if _, err := store.seed().ExecContext(ctx, `INSERT INTO database_metrics (project_id, timestamp, active_connections) VALUES ($1, $2, $3)`,
			sample.project, sample.at, sample.active); err != nil {
			t.Fatal(err)
		}
	}
	got, err := console.TrafficAnalytics(ctx, adminconsole.TrafficWindowDays)
	if err != nil {
		t.Fatal(err)
	}
	if got.PeakConnections != 20 || len(got.PeakConnectionsDay) != adminconsole.TrafficWindowDays {
		t.Fatalf("traffic = %+v, want a peak of 20 (14 + 6) over 7 days; the 10-day-old sample is outside", got)
	}
}

var _ adminconsole.AnalyticsReader = (*AdminConsole)(nil)

func TestMetricsKeepADatabaseSizeUnderAGibibyte(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	size := int64(300 << 20)
	zero := int64(0)
	now := &domain.FlexTime{Time: time.Now()}
	if err := store.AppendMetrics(ctx, &domain.DatabaseMetrics{ProjectID: "p1", Timestamp: now, Status: "ACTIVE", DatabaseSizeBytes: &size, DatabaseSizeGB: &zero}); err != nil {
		t.Fatal(err)
	}
	history, err := store.GetMetricsHistory(ctx, "p1", 1)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %v, %v", history, err)
	}
	if got := history[0].DatabaseSizeBytes; got == nil || *got != size {
		t.Fatalf("database size bytes = %v, want %d: a 300 MiB database is not 0 GB", got, size)
	}
}

func seedSizedProject(t *testing.T, store *Store, project, name string, bytes int64, at time.Time) {
	t.Helper()
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ($1, '', '', 'ACTIVE', $2, 'ns-'||$1, '1Gi', FALSE, NOW()) ON CONFLICT DO NOTHING`, project, name)
	mustExec(t, store, `INSERT INTO database_metrics (project_id, timestamp, database_size_bytes) VALUES ($1, $2, $3)`, project, at, bytes)
}

func TestStorageAnalyticsSumsEachProjectsLatestSize(t *testing.T) {
	store, console := analyticsFixture(t, nil)
	now := time.Now()
	seedSizedProject(t, store, "p1", "alpha", 100<<20, now.Add(-2*time.Hour))
	seedSizedProject(t, store, "p1", "alpha", 300<<20, now.Add(-time.Minute))
	seedSizedProject(t, store, "p2", "beta", 50<<20, now.Add(-time.Minute))
	mustExec(t, store, `INSERT INTO database_metrics (project_id, timestamp) VALUES ('p2', $1)`, now)
	mustExec(t, store, `INSERT INTO storage_quota (project_id, bytes_used) VALUES ('p1', 7), ('p2', 5)`)
	got, err := console.StorageAnalytics(context.Background(), adminconsole.AnalyticsWindowDays)
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseBytes != 350<<20 || got.ProjectsMeasured != 2 {
		t.Fatalf("database = %d bytes over %d projects, want the latest sizes 300+50 MiB over 2", got.DatabaseBytes, got.ProjectsMeasured)
	}
	if len(got.Largest) != 2 || got.Largest[0].ProjectID != "p1" || got.Largest[0].ProjectName != "alpha" || got.Largest[0].Bytes != 300<<20 {
		t.Fatalf("largest = %+v, want alpha first", got.Largest)
	}
	if got.ObjectBytes != 12 {
		t.Fatalf("object bytes = %d, want 12", got.ObjectBytes)
	}
}

func TestStorageAnalyticsCountsBackupsByStatusInTheWindow(t *testing.T) {
	store, console := analyticsFixture(t, nil)
	now := time.Now()
	for _, row := range []struct {
		id, status string
		ago        time.Duration
	}{{"b1", statusDone, time.Hour}, {"b2", statusDone, 3 * time.Hour}, {"b3", statusFailed, 2 * time.Hour}, {"b4", statusRunning, time.Minute}, {"old", statusDone, 45 * day}} {
		mustExec(t, store, `INSERT INTO backup_records (id, project_id, timestamp, type, status) VALUES ($1, 'p1', $2, 'SCHEDULED', $3)`, row.id, now.Add(-row.ago), row.status)
	}
	got, err := console.StorageAnalytics(context.Background(), adminconsole.AnalyticsWindowDays)
	if err != nil {
		t.Fatal(err)
	}
	b := got.Backups
	if b.Total != 4 || b.Completed != 2 || b.Failed != 1 || b.InProgress != 1 {
		t.Fatalf("backups = %+v, want 4 in the window: 2 completed, 1 failed, 1 in progress", b)
	}
	if b.LastCompletedAt == "" || len(b.PerDay) != adminconsole.AnalyticsWindowDays {
		t.Fatalf("backups = %+v, want the last completion and a day per window day", b)
	}
}

func TestTrafficAnalyticsReadsRequestsAndEgress(t *testing.T) {
	store, console := analyticsFixture(t, nil)
	midday := time.Now().UTC().Truncate(day).Add(-day).Add(12 * time.Hour)
	mustExec(t, store, `INSERT INTO request_metrics (project_id, timestamp, family, requests, server_errors) VALUES
		('p1', $1, 'graphql', 100, 4), ('p2', $1, 'rest', 50, 0), ('p1', $2, 'graphql', 999, 9)`, midday, midday.Add(-9*day))
	mustExec(t, store, `INSERT INTO app_net_hourly (hour, project_id, app_id, samples, avg_rx_bps, avg_tx_bps, max_tx_bps, max_instance_tx_bps)
		VALUES ($1, 'p1', 'a1', 60, 0, 1000, 1000, 1000)`, midday.Truncate(time.Hour))
	// A minute after the last rolled hour counts once; one inside a rolled hour does not count twice.
	mustExec(t, store, `INSERT INTO app_net_samples (ts, project_id, app_id, instances, rx_bps, tx_bps, max_instance_tx_bps) VALUES
		($1, 'p1', 'a1', 1, 0, 500, 500), ($2, 'p1', 'a1', 1, 0, 9999, 9999)`, midday.Truncate(time.Hour).Add(time.Hour+time.Minute), midday.Truncate(time.Hour).Add(time.Minute))
	got, err := console.TrafficAnalytics(context.Background(), adminconsole.TrafficWindowDays)
	if err != nil {
		t.Fatal(err)
	}
	if got.Requests != 150 || !got.RequestsCollected || len(got.RequestsPerDay) != adminconsole.TrafficWindowDays {
		t.Fatalf("requests = %d collected=%v, want 150 (the 9-day-old rows are outside)", got.Requests, got.RequestsCollected)
	}
	flagged := 0
	for _, d := range got.RequestsPerDay {
		flagged += d.Flagged
	}
	if flagged != 4 {
		t.Fatalf("server errors = %d, want 4", flagged)
	}
	if got.EgressBytes != 1000*3600+500*60 || !got.EgressCollected {
		t.Fatalf("egress = %d collected=%v, want a rolled hour of 60 samples at 1000 B/s plus one later minute at 500 B/s", got.EgressBytes, got.EgressCollected)
	}
}

func TestTrafficAnalyticsSaysWhenNothingIsCollected(t *testing.T) {
	_, console := analyticsFixture(t, nil)
	got, err := console.TrafficAnalytics(context.Background(), adminconsole.TrafficWindowDays)
	if err != nil {
		t.Fatal(err)
	}
	if got.RequestsCollected || got.EgressCollected || got.Requests != 0 {
		t.Fatalf("traffic = %+v, want nothing collected on an empty install", got)
	}
}

func TestSavingABackupRecordAgainUpdatesItInPlace(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	records := store.BackupRecords()
	started := time.Now().UTC().Format(time.RFC3339)
	if err := records.Save(ctx, &domain.BackupRecord{ID: "b1", ProjectID: "p1", Timestamp: started, Type: "SCHEDULED", Status: statusRunning}); err != nil {
		t.Fatal(err)
	}
	if err := records.Save(ctx, &domain.BackupRecord{ID: "b1", ProjectID: "p1", Timestamp: started, Type: "SCHEDULED", Status: statusDone}); err != nil {
		t.Fatal(err)
	}
	got, err := records.ListByProject(ctx, "p1")
	if err != nil || len(got) != 1 || got[0].Status != statusDone {
		t.Fatalf("records = %+v, %v; want one row now COMPLETED", got, err)
	}
}

func TestInProgressProjectsNamesOnlyProjectsWithARunningBackup(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	records := store.BackupRecords()
	at := time.Now().UTC().Format(time.RFC3339)
	for _, r := range []domain.BackupRecord{
		{ID: "r1", ProjectID: "running", Timestamp: at, Type: "MANUAL", Status: statusRunning},
		{ID: "r2", ProjectID: "finished", Timestamp: at, Type: "MANUAL", Status: statusDone},
	} {
		if err := records.Save(ctx, &r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := records.InProgressProjects(ctx)
	if err != nil || len(got) != 1 || !got["running"] {
		t.Fatalf("running projects = %v, %v; want only running", got, err)
	}
}
