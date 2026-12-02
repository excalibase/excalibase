//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/egresscap"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

var (
	capNovember = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	capDecember = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

func capOf(owner string, month time.Time) egresscap.Cap {
	return egresscap.Cap{ProjectID: "p-first", ProjectName: "Shop", OwnerID: owner, OrgID: "o-1", Tier: "free", Month: month, TxBytes: 2500, CapBytes: 1000, ThrottleBps: 64000}
}

// seedProject gives the store an org owned by owner with one project in it.
func seedProject(t *testing.T, store *Store, owner, org, project string) {
	t.Helper()
	user := domain.User{ID: owner, Username: owner, Email: owner + "@x.test", Role: "user", Active: true, Kind: "human", PasswordHash: testutil.FixturePasswordHash()}
	if existing, _ := store.FindUserByID(context.Background(), owner); existing == nil {
		if err := store.CreateUser(context.Background(), &user); err != nil {
			t.Fatalf("create %s: %v", owner, err)
		}
	}
	mustExec(t, store, `INSERT INTO orgs (id, name, slug, owner_id) VALUES ($1, $1, $1, $2) ON CONFLICT DO NOTHING`, org, owner)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ($1, $2, '', 'ACTIVE', $1, 'ns-'||$1, '1Gi', FALSE, NOW())`, project, org)
}

func TestEgressCaps_ARecordIsNewOnceAndEveryProjectOfTheOwnerIsOverInItsMonth(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedProject(t, store, "u-1", "o-1", "p-old")
	seedProject(t, store, "u-1", "o-1", "p-new")
	seedProject(t, store, "u-2", "o-2", "p-other")
	fresh, err := store.RecordCap(ctx, capOf("u-1", capNovember))
	if err != nil || !fresh {
		t.Fatalf("first record: %v %v", fresh, err)
	}
	again := capOf("u-1", capNovember)
	again.TxBytes = 9000
	if fresh, err = store.RecordCap(ctx, again); err != nil || fresh {
		t.Fatalf("a repeat is not new: %v %v", fresh, err)
	}
	for _, project := range []string{"p-old", "p-new"} {
		for month, want := range map[time.Time]bool{capNovember: true, capDecember: false} {
			got, err := store.ProjectOverEgressCap(ctx, project, month)
			if err != nil || got != want {
				t.Errorf("%s over cap in %v = %v (%v), want %v", project, month, got, err, want)
			}
		}
	}
	if got, _ := store.ProjectOverEgressCap(ctx, "p-other", capNovember); got {
		t.Error("another owner's project is not capped")
	}
	if got, _ := store.ProjectOverEgressCap(ctx, "p-unknown", capNovember); got {
		t.Error("a project nobody owns is not capped")
	}
}

func TestEgressCaps_TheMailIsOwedUntilItIsSentOrGivenUpOn(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, c := range []egresscap.Cap{capOf("u-1", capNovember), capOf("u-2", capNovember), capOf("u-3", capNovember), capOf("u-1", capDecember)} {
		if _, err := store.RecordCap(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	owed, err := store.UnnotifiedCaps(ctx, capNovember)
	if err != nil || len(owed) != 3 || owed[0].Attempts != 0 || !owed[0].LastAttempt.IsZero() {
		t.Fatalf("owed %+v %v", owed, err)
	}
	at := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	if err := store.RecordNoticeAttempt(ctx, "u-1", capNovember, at, true, false); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordNoticeAttempt(ctx, "u-2", capNovember, at, false, false); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordNoticeAttempt(ctx, "u-3", capNovember, at, false, true); err != nil {
		t.Fatal(err)
	}
	owed, _ = store.UnnotifiedCaps(ctx, capNovember)
	if len(owed) != 1 || owed[0].OwnerID != "u-2" || owed[0].Attempts != 1 || !owed[0].LastAttempt.Equal(at) || owed[0].CapBytes != 1000 || owed[0].ThrottleBps != 64000 || !owed[0].Month.Equal(capNovember) {
		t.Errorf("only the failed-but-not-given-up owner is still owed: %+v", owed)
	}
}

func TestEgressCaps_PruneDropsOnlyOlderMonthsAndKeepsNoForeignKeys(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	seedProject(t, store, "u-1", "o-1", "p1")
	for _, month := range []time.Time{capNovember.AddDate(0, -4, 0), capNovember} {
		if _, err := store.RecordCap(ctx, capOf("u-1", month)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PruneCaps(ctx, capNovember.AddDate(0, -3, 0)); err != nil {
		t.Fatal(err)
	}
	if old, _ := store.ProjectOverEgressCap(ctx, "p1", capNovember.AddDate(0, -4, 0)); old {
		t.Error("the old month must be pruned")
	}
	if now, _ := store.ProjectOverEgressCap(ctx, "p1", capNovember); !now {
		t.Error("the current month must stay")
	}
	var references int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pg_constraint WHERE conrelid = 'egress_caps'::regclass AND contype = 'f'`).Scan(&references); err != nil || references != 0 {
		t.Errorf("egress_caps must reference nothing: %d %v", references, err)
	}
}

func TestEgressCaps_MonthBytesAreSummedPerOwnerAcrossProjectsAndDeletedApps(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)
	stamped := func(at time.Time, project, app, owner string, tx float64) netmeter.Sample {
		s := netmeter.Sample{At: at, ProjectID: project, AppID: app, TxBps: tx}
		s.OwnerID, s.Tier = owner, "free"
		return s
	}
	batch := []netmeter.Sample{
		stamped(time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC), "p-deleted", "a", "u-1", 100),     // an old hour, rolled up: 6000
		stamped(time.Date(2026, 11, 3, 8, 1, 0, 0, time.UTC), "p-deleted", "a", "u-1", 100),     // 6000
		stamped(time.Date(2026, 11, 26, 10, 5, 0, 0, time.UTC), "p-new", "b", "u-1", 10),        // the open hour: 600
		stamped(time.Date(2026, 11, 26, 10, 6, 0, 0, time.UTC), "p-two", "a", "u-2", 1),         // 60
		stamped(time.Date(2026, 10, 31, 23, 59, 0, 0, time.UTC), "p-deleted", "a", "u-1", 5000), // last month: not counted
		stamped(time.Date(2026, 11, 26, 10, 7, 0, 0, time.UTC), "p-old-row", "a", "", 99),       // no owner stamp: cannot be attributed
	}
	if err := store.AppendNetSamples(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneNetSamples(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := store.MonthTxBytesByOwner(ctx, capNovember, []string{"free", "standard"})
	if err != nil {
		t.Fatal(err)
	}
	if got["u-1"] != 12600 || got["u-2"] != 60 || len(got) != 2 {
		t.Errorf("month bytes %v, want u-1=12600 (a deleted project and a new one) u-2=60", got)
	}
}

func TestEgressCaps_TheCapShowsOnTheReviewListAsOneRowPerOwner(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	finding := behaviour.Finding{
		Subject: behaviour.Subject{OwnerID: "u-1", OrgID: "o-1", ProjectID: "p1", ProjectName: "Shop", Tier: "free"},
		Signal:  behaviour.SignalMonthlyEgressCap, Magnitude: 250,
		Evidence: map[string]float64{"txBytes": 2500, "capBytes": 1000, "percentOfCap": 250, "throttleBps": 64000},
	}
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	if got, err := store.RecordFinding(ctx, finding, at, reviewRules); err != nil || got != behaviour.OutcomeOpened {
		t.Fatalf("first: %v %v", got, err)
	}
	finding.Magnitude, finding.Evidence["txBytes"] = 300, 3000
	if got, err := store.RecordFinding(ctx, finding, at.Add(time.Hour), reviewRules); err != nil || got != behaviour.OutcomeUpdated {
		t.Fatalf("a refresh updates the open row: %v %v", got, err)
	}
	reviews, _, err := store.ListReviews(ctx, "open", false, 0)
	if err != nil || len(reviews) != 1 {
		t.Fatalf("reviews %+v %v", reviews, err)
	}
	r := reviews[0]
	if r.Signal != behaviour.SignalMonthlyEgressCap || r.ProjectID != "p1" || r.AppID != "" || r.Evidence["txBytes"] != 3000 || r.Peak != 300 {
		t.Errorf("review %+v", r)
	}
}

func TestEgressCaps_PaidPlanTrafficDoesNotCountTowardTheFreeAllowance(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)
	row := func(minute int, project, tier string, tx float64) netmeter.Sample {
		s := netmeter.Sample{At: time.Date(2026, 11, 26, 10, minute, 0, 0, time.UTC), ProjectID: project, AppID: "a", TxBps: tx}
		s.OwnerID, s.Tier = "u-1", tier
		return s
	}
	if err := store.AppendNetSamples(ctx, []netmeter.Sample{row(1, "p-free", "free", 10), row(2, "p-paid", "enterprise", 1000), row(3, "p-unstamped", "", 500)}); err != nil {
		t.Fatal(err)
	}
	got, err := store.MonthTxBytesByOwner(ctx, capNovember, []string{"free"})
	if err != nil {
		t.Fatal(err)
	}
	if got["u-1"] != 600 {
		t.Errorf("only the Free project's 600 bytes count, got %v", got)
	}
	if err := store.PruneNetSamples(ctx, now.Add(2*time.Hour)); err != nil { // roll the hour up: the hourly rows follow the same rule
		t.Fatal(err)
	}
	if got, _ = store.MonthTxBytesByOwner(ctx, capNovember, []string{"free"}); got["u-1"] != 600 {
		t.Errorf("rolled-up rows follow the same rule: %v", got)
	}
}
