//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/egresscap"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
)

var (
	capNovember = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	capDecember = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

func capOf(project string, month time.Time) egresscap.Cap {
	return egresscap.Cap{ProjectID: project, ProjectName: "Shop", OwnerID: "u-1", OrgID: "o-1", Tier: "free", Month: month, TxBytes: 2500, CapBytes: 1000, ThrottleBps: 64000}
}

func TestEgressCaps_ARecordIsNewOnceAndOverOnlyInItsMonth(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	fresh, err := store.RecordCap(ctx, capOf("p1", capNovember))
	if err != nil || !fresh {
		t.Fatalf("first record: %v %v", fresh, err)
	}
	again := capOf("p1", capNovember)
	again.TxBytes = 9000
	if fresh, err = store.RecordCap(ctx, again); err != nil || fresh {
		t.Fatalf("a repeat is not new: %v %v", fresh, err)
	}
	for month, want := range map[time.Time]bool{capNovember: true, capDecember: false} {
		got, err := store.ProjectOverEgressCap(ctx, "p1", month)
		if err != nil || got != want {
			t.Errorf("over cap in %v = %v (%v), want %v", month, got, err, want)
		}
	}
	if got, _ := store.ProjectOverEgressCap(ctx, "p-other", capNovember); got {
		t.Error("another project is not capped")
	}
}

func TestEgressCaps_TheMailIsOwedUntilItIsMarkedSent(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, c := range []egresscap.Cap{capOf("p1", capNovember), capOf("p2", capNovember), capOf("p1", capDecember)} {
		if _, err := store.RecordCap(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	owed, err := store.UnnotifiedCaps(ctx, capNovember)
	if err != nil || len(owed) != 2 {
		t.Fatalf("owed %+v %v", owed, err)
	}
	if err := store.MarkNotified(ctx, "p1", capNovember, time.Now()); err != nil {
		t.Fatal(err)
	}
	owed, _ = store.UnnotifiedCaps(ctx, capNovember)
	if len(owed) != 1 || owed[0].ProjectID != "p2" || owed[0].OwnerID != "u-1" || owed[0].CapBytes != 1000 || owed[0].ThrottleBps != 64000 || !owed[0].Month.Equal(capNovember) {
		t.Errorf("owed after marking p1: %+v", owed)
	}
}

func TestEgressCaps_PruneDropsOnlyOlderMonthsAndKeepsNoForeignKeys(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, month := range []time.Time{capNovember.AddDate(0, -4, 0), capNovember} {
		if _, err := store.RecordCap(ctx, capOf("p1", month)); err != nil {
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

func TestEgressCaps_MonthTxBytesAddsHoursAndTheMinutesAfterThemPerProject(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 10, 30, 0, 0, time.UTC)
	var batch []netmeter.Sample
	for minute := 0; minute < 2; minute++ { // an old hour: 2 minutes at 100 B/s each = 12000 bytes, rolled up
		batch = append(batch, netmeter.Sample{At: time.Date(2026, 11, 3, 8, minute, 0, 0, time.UTC), ProjectID: "p1", AppID: "a", TxBps: 100})
	}
	batch = append(batch,
		netmeter.Sample{At: time.Date(2026, 11, 26, 10, 5, 0, 0, time.UTC), ProjectID: "p1", AppID: "b", TxBps: 10},    // the open hour: 600 bytes
		netmeter.Sample{At: time.Date(2026, 11, 26, 10, 6, 0, 0, time.UTC), ProjectID: "p2", AppID: "a", TxBps: 1},     // 60 bytes
		netmeter.Sample{At: time.Date(2026, 10, 31, 23, 59, 0, 0, time.UTC), ProjectID: "p1", AppID: "a", TxBps: 5000}, // last month: not counted
	)
	if err := store.AppendNetSamples(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneNetSamples(ctx, now); err != nil {
		t.Fatal(err)
	}
	got, err := store.MonthTxBytes(ctx, capNovember)
	if err != nil {
		t.Fatal(err)
	}
	if got["p1"] != 12600 || got["p2"] != 60 {
		t.Errorf("month bytes %v, want p1=12600 (two apps) p2=60", got)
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
	reviews, err := store.ListReviews(ctx, "open")
	if err != nil || len(reviews) != 1 {
		t.Fatalf("reviews %+v %v", reviews, err)
	}
	r := reviews[0]
	if r.Signal != behaviour.SignalMonthlyEgressCap || r.ProjectID != "p1" || r.AppID != "" || r.Evidence["txBytes"] != 3000 || r.Peak != 300 {
		t.Errorf("review %+v", r)
	}
}
