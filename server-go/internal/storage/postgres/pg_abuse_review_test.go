//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
)

var reviewRules = behaviour.Rules{MuteDays: 14, GrowthFactor: 2}

func reviewFinding(app string, magnitude float64) behaviour.Finding {
	return behaviour.Finding{
		Subject: behaviour.Subject{OwnerID: "u-cust", OrgID: "o-cust", ProjectID: "p-cust", ProjectName: "Shop", AppID: app, AppName: "web", Tier: "free"},
		Signal:  behaviour.SignalRelaySymmetry, Magnitude: magnitude,
		Evidence: map[string]float64{"ratio": 1, "avgTxBps": magnitude * 1000, "percentOfReference": magnitude},
	}
}

func record(t *testing.T, store *Store, f behaviour.Finding, at time.Time) behaviour.Outcome {
	t.Helper()
	outcome, err := store.RecordFinding(context.Background(), f, at, reviewRules)
	if err != nil {
		t.Fatalf("RecordFinding: %v", err)
	}
	return outcome
}

func listAll(t *testing.T, store *Store) []behaviour.Review {
	t.Helper()
	reviews, _, err := store.ListReviews(context.Background(), "", false, 0)
	if err != nil {
		t.Fatal(err)
	}
	return reviews
}

func TestReviews_OneOpenRowPerOwnerAppAndSignalRepeatsOnlyUpdateIt(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	if got := record(t, store, reviewFinding("a1", 60), t0); got != behaviour.OutcomeOpened {
		t.Fatalf("first finding: %v", got)
	}
	if got := record(t, store, reviewFinding("a1", 75), t0.Add(5*time.Minute)); got != behaviour.OutcomeUpdated {
		t.Fatalf("a repeat: %v", got)
	}
	record(t, store, reviewFinding("a1", 65), t0.Add(10*time.Minute))
	reviews := listAll(t, store)
	if len(reviews) != 1 {
		t.Fatalf("one open row, got %d", len(reviews))
	}
	r := reviews[0]
	if !r.FirstSeen.Equal(t0) || !r.LastSeen.Equal(t0.Add(10*time.Minute)) || r.Peak != 75 || r.Evidence["percentOfReference"] != 65 {
		t.Fatalf("first seen stays, last seen and evidence follow, the peak is the highest: %+v", r)
	}
	record(t, store, reviewFinding("a2", 60), t0)
	other := reviewFinding("a1", 60)
	other.Signal = behaviour.SignalSustainedEgress
	record(t, store, other, t0)
	if got := len(listAll(t, store)); got != 3 {
		t.Fatalf("another app and another signal are their own rows: %d", got)
	}
}

func TestReviews_ARepeatRefreshesTheSnapshotOfNamesAndTier(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	renamed := reviewFinding("a1", 60)
	renamed.AppName, renamed.ProjectName, renamed.Tier = "web-v2", "Shop 2", "standard"
	record(t, store, renamed, t0.Add(time.Minute))
	r := listAll(t, store)[0]
	if r.AppName != "web-v2" || r.ProjectName != "Shop 2" || r.Tier != "standard" || r.OwnerID != "u-cust" {
		t.Fatalf("the names and tier follow the latest finding, the owner stays: %+v", r)
	}
}

func TestReviews_AnOwnerLevelFindingIsItsOwnRow(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	ownerLevel := reviewFinding("", 90)
	ownerLevel.ProjectID, ownerLevel.ProjectName = "", ""
	record(t, store, ownerLevel, t0)
	record(t, store, ownerLevel, t0.Add(time.Minute))
	if got := len(listAll(t, store)); got != 2 {
		t.Fatalf("rows = %d", got)
	}
}

func TestReviews_DismissMutesForDaysUnlessTheFindingGrows(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	id := listAll(t, store)[0].ID
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{id}, Actor: "admin-1", Reason: "checked", Now: t0.Add(time.Hour), MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if got := record(t, store, reviewFinding("a1", 70), t0.Add(2*time.Hour)); got != behaviour.OutcomeSuppressed {
		t.Fatalf("a smaller repeat inside the mute: %v", got)
	}
	if got := record(t, store, reviewFinding("a1", 119), t0.Add(24*time.Hour)); got != behaviour.OutcomeSuppressed {
		t.Fatalf("just under double the dismissed peak, still muted: %v", got)
	}
	if got := record(t, store, reviewFinding("a1", 130), t0.Add(25*time.Hour)); got != behaviour.OutcomeOpened {
		t.Fatalf("past double the dismissed peak opens a new review: %v", got)
	}
	reviews := listAll(t, store)
	var open, dismissed int
	for _, r := range reviews {
		switch r.Status {
		case behaviour.StatusOpen:
			open++
		case behaviour.StatusDismissed:
			dismissed++
			if r.DismissedBy != "admin-1" || r.DismissedPeak != 60 || r.MuteUntil == nil || !r.MuteUntil.Equal(t0.Add(time.Hour+14*24*time.Hour)) {
				t.Errorf("the dismissed row keeps who, the peak at the time and until when: %+v", r)
			}
		}
	}
	if open != 1 || dismissed != 1 {
		t.Fatalf("open %d dismissed %d", open, dismissed)
	}
}

func TestReviews_AfterTheMuteAnyFindingOpensANewReview(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	if err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{listAll(t, store)[0].ID}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if got := record(t, store, reviewFinding("a1", 50), t0.Add(15*24*time.Hour)); got != behaviour.OutcomeOpened {
		t.Fatalf("the mute ran out: %v", got)
	}
}

func TestReviews_DismissOfAnUnknownOrClosedReviewIsAnError(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{999}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14}); err == nil {
		t.Fatal("an unknown review cannot be dismissed")
	}
	record(t, store, reviewFinding("a1", 60), t0)
	id := listAll(t, store)[0].ID
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{id}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{id}, Actor: "admin-2", Reason: "checked", Now: t0, MuteDays: 14}); err == nil {
		t.Fatal("a review already dismissed is not dismissed twice")
	}
}

func TestReviews_RefuseEvidenceOutsideTheFixedNumericKeys(t *testing.T) {
	store := testStore(t)
	f := reviewFinding("a1", 60)
	f.Evidence["destination"] = 1
	if _, err := store.RecordFinding(context.Background(), f, time.Now(), reviewRules); err == nil {
		t.Fatal("evidence may carry only the fixed numeric keys")
	}
}

func TestReviews_SurviveTheAppProjectAndAccountBeingDeleted(t *testing.T) {
	store, _ := consoleFixture(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a-run", 60), t0)
	if _, err := store.seed().ExecContext(ctx, `DELETE FROM apps WHERE project_id = 'p-cust'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().ExecContext(ctx, `DELETE FROM database_instances WHERE project_id = 'p-cust'`); err != nil {
		t.Fatal(err)
	}
	reviews := listAll(t, store)
	if len(reviews) != 1 || reviews[0].OwnerID != "u-cust" || reviews[0].ProjectName != "Shop" || reviews[0].AppName != "web" {
		t.Fatalf("the snapshot stays: %+v", reviews)
	}
	var foreignKeys int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM information_schema.table_constraints WHERE constraint_type = 'FOREIGN KEY' AND table_name = 'abuse_review'`).Scan(&foreignKeys); err != nil || foreignKeys != 0 {
		t.Fatalf("foreign keys on abuse_review: %d %v", foreignKeys, err)
	}
}

func TestReviews_PruneDropsOldDismissedOnlyKeepsOpenAndActioned(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("old-dismissed", 60), t0)
	record(t, store, reviewFinding("new-dismissed", 60), t0)
	record(t, store, reviewFinding("open", 60), t0)
	record(t, store, reviewFinding("actioned", 60), t0)
	ids := map[string]int64{}
	for _, r := range listAll(t, store) {
		ids[r.AppID] = r.ID
	}
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{ids["old-dismissed"]}, Actor: "a", Reason: "checked", Now: t0.Add(-200 * 24 * time.Hour), MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{ids["new-dismissed"]}, Actor: "a", Reason: "checked", Now: t0.Add(-10 * 24 * time.Hour), MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().ExecContext(ctx, `UPDATE abuse_review SET status = 'actioned', dismissed_at = $2 WHERE id = $1`, ids["actioned"], t0.Add(-400*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneReviews(ctx, t0, 180); err != nil {
		t.Fatal(err)
	}
	left := map[string]string{}
	for _, r := range listAll(t, store) {
		left[r.AppID] = r.Status
	}
	if len(left) != 3 || left["old-dismissed"] != "" || left["new-dismissed"] != "dismissed" || left["open"] != "open" || left["actioned"] != "actioned" {
		t.Fatalf("left = %v", left)
	}
}

func TestReviews_ListFiltersByStatus(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	record(t, store, reviewFinding("a2", 60), t0)
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{listAll(t, store)[0].ID}, Actor: "x", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	open, _, _ := store.ListReviews(ctx, behaviour.StatusOpen, false, 0)
	dismissed, _, _ := store.ListReviews(ctx, behaviour.StatusDismissed, false, 0)
	if len(open) != 1 || len(dismissed) != 1 {
		t.Fatalf("open %d dismissed %d", len(open), len(dismissed))
	}
}

func TestNetHistory_RecentMinutesAndVolumes(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 30, 0, 0, time.UTC)
	hour := now.Add(-5 * time.Hour).Truncate(time.Hour) // a finished, rolled-up hour
	if _, err := store.seed().ExecContext(ctx, `INSERT INTO app_net_hourly (hour, project_id, app_id, samples, avg_rx_bps, avg_tx_bps, max_tx_bps, max_instance_tx_bps)
		VALUES ($1, 'p-cust', 'a-run', 30, 100, 200, 300, 300), ($2, 'p-cust', 'a-run', 30, 100, 200, 300, 300)`,
		hour, now.Add(-20*24*time.Hour).Truncate(time.Hour)); err != nil {
		t.Fatal(err)
	}
	samples := []netmeter.Sample{
		netSample(now.Add(-10*time.Minute), "a-run", 10, 20, 20), // in the window, after the last rolled hour
		netSample(now.Add(-2*time.Minute), "a-run", 10, 20, 20),
		netSample(now.Add(-3*time.Hour), "a-run", 10, 20, 20),  // in the day, not the window
		netSample(now.Add(-30*time.Hour), "a-run", 10, 20, 20), // not in the day, and inside an hour already rolled
	}
	for i := range samples {
		samples[i].ProjectID = "p-cust"
	}
	if err := store.AppendNetSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	recent, err := store.RecentNetMinutes(ctx, now.Add(-60*time.Minute))
	if err != nil || len(recent) != 2 || !recent[0].At.Before(recent[1].At) {
		t.Fatalf("recent = %+v %v: the window only, oldest first", recent, err)
	}
	volumes, err := store.NetVolumes(ctx, now)
	if err != nil || len(volumes) != 1 {
		t.Fatalf("volumes = %+v %v", volumes, err)
	}
	v := volumes[0]
	// day: three minute rows within 24 h at 20 B/s tx for 60 s; month: two hourly rows (200 B/s x 30 sampled minutes x 60 s, not a full hour) plus the minutes after the last rolled hour.
	if v.ProjectID != "p-cust" || v.AppID != "a-run" || v.TxDay != 3*20*60 || v.RxDay != 3*10*60 {
		t.Fatalf("day = %+v", v)
	}
	wantMonth := 2*200.0*30*60 + 3*20*60
	if v.Tx30d != wantMonth {
		t.Fatalf("30 day tx = %v, want %v", v.Tx30d, wantMonth)
	}
}

func TestReviewDirectory_NamesEachAppAndProjectWithItsOwnerAndTier(t *testing.T) {
	store, _ := consoleFixture(t)
	apps, projects, err := store.ReviewDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byApp := map[string]behaviour.Subject{}
	for _, a := range apps {
		byApp[a.ProjectID+"/"+a.AppID] = a
	}
	run := byApp["p-cust/a-run"]
	if len(apps) != 2 || run.OwnerID != "u-cust" || run.OrgID != "o-cust" || run.ProjectName != "p-cust" || run.AppName != "a-run" || run.Tier != "free" {
		t.Fatalf("apps = %+v", apps)
	}
	if byApp["p-cust/a-run"].RunningSince.IsZero() || !byApp["p-cust/a-stopped"].RunningSince.IsZero() {
		t.Fatalf("only a running app has a running-since time: %+v", byApp)
	}
	if projects["p-other"].OwnerID != "u-other" || projects["p-cust"].AppID != "" {
		t.Fatalf("projects = %+v", projects)
	}
}

func stampedSample(at time.Time, app string, tx float64) netmeter.Sample {
	sample := netSample(at, app, tx, tx, tx)
	sample.ProjectID, sample.OwnerID, sample.Tier = "p-cust", "u-cust", "free"
	return sample
}

func TestProjectOwners_NamesEachProjectsOwnerAndTier(t *testing.T) {
	store, _ := consoleFixture(t)
	owners, err := store.ProjectOwners(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if owners["p-cust"] != (netmeter.Owner{ID: "u-cust", Tier: "free"}) || owners["p-other"].ID != "u-other" {
		t.Fatalf("owners = %+v", owners)
	}
}

// HIGH: deleting a project must not reset its owner's evidence. The owner and
// tier live on the minute rows, the hourly rollups and the volumes read from them.
func TestNetHistory_AnOwnersTrafficSurvivesTheProjectBeingDeleted(t *testing.T) {
	store, _ := consoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 30, 0, 0, time.UTC)
	rolledHour := now.Add(-5 * time.Hour).Truncate(time.Hour)
	if _, err := store.seed().ExecContext(ctx, `INSERT INTO app_net_hourly (hour, project_id, app_id, samples, avg_rx_bps, avg_tx_bps, max_tx_bps, max_instance_tx_bps, owner_id, tier)
		VALUES ($1, 'p-cust', 'a-run', 60, 100, 200, 300, 300, 'u-cust', 'free')`, rolledHour); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendNetSamples(ctx, []netmeter.Sample{stampedSample(now.Add(-10*time.Minute), "a-run", 20), stampedSample(now.Add(-2*time.Minute), "a-run", 20)}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`DELETE FROM apps WHERE project_id = 'p-cust'`, `DELETE FROM database_instances WHERE project_id = 'p-cust'`} {
		if _, err := store.seed().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	minutes, err := store.RecentNetMinutes(ctx, now.Add(-time.Hour))
	if err != nil || len(minutes) != 2 || minutes[0].OwnerID != "u-cust" || minutes[0].Tier != "free" {
		t.Fatalf("minutes = %+v %v", minutes, err)
	}
	hours, err := store.RecentNetHours(ctx, now.Add(-24*time.Hour))
	if err != nil || len(hours) != 1 || hours[0].OwnerID != "u-cust" || hours[0].Tier != "free" || hours[0].AvgTxBps != 20 || hours[0].Samples != 2 {
		t.Fatalf("hours = %+v %v", hours, err)
	}
	volumes, err := store.NetVolumes(ctx, now)
	if err != nil || len(volumes) != 1 || volumes[0].OwnerID != "u-cust" || volumes[0].Tier != "free" {
		t.Fatalf("volumes = %+v %v", volumes, err)
	}
	if owners, _ := store.ProjectOwners(ctx); len(owners) != 1 || owners["p-cust"].ID != "" {
		t.Fatalf("the directory forgot the project, as it does: %+v", owners)
	}
}

func TestNetSamples_RollUpKeepsTheOwnerAndTier(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 30, 0, 0, time.UTC)
	first := now.Add(-3 * time.Hour).Truncate(time.Hour)
	var batch []netmeter.Sample
	for i := 0; i < 3; i++ {
		sample := stampedSample(first.Add(time.Duration(i)*time.Minute), "a-run", 10)
		sample.ProjectID = "proj-1"
		batch = append(batch, sample)
	}
	if err := store.AppendNetSamples(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneNetSamples(ctx, now); err != nil {
		t.Fatal(err)
	}
	hourly, err := store.ListNetHourly(ctx, "proj-1", "a-run", first.Add(-time.Hour))
	if err != nil || len(hourly) != 1 || hourly[0].OwnerID != "u-cust" || hourly[0].Tier != "free" {
		t.Fatalf("hourly = %+v %v", hourly, err)
	}
}

func TestReviews_AnOwnerLevelFindingIsOneRowPerTierBucket(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	for _, tier := range []string{"free", "standard"} {
		f := reviewFinding("", 90)
		f.Tier = tier
		record(t, store, f, t0)
		record(t, store, f, t0.Add(time.Minute))
	}
	reviews := listAll(t, store)
	if len(reviews) != 2 {
		t.Fatalf("the Free bucket and the Standard bucket of one owner are two rows: %+v", reviews)
	}
	for _, r := range reviews {
		if r.Tier == "free" {
			if err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{r.ID}, Actor: "a", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
				t.Fatal(err)
			}
		}
	}
	free, standard := reviewFinding("", 90), reviewFinding("", 90)
	free.Tier, standard.Tier = "free", "standard"
	if got := record(t, store, free, t0.Add(time.Hour)); got != behaviour.OutcomeSuppressed {
		t.Fatalf("the Free bucket's dismissal mutes the Free bucket: %v", got)
	}
	if got := record(t, store, standard, t0.Add(time.Hour)); got != behaviour.OutcomeUpdated {
		t.Fatalf("and leaves the Standard bucket's open row alone: %v", got)
	}
}

func TestReviews_ADismissedBucketDoesNotMuteTheOwnersOtherBucket(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	free, standard := reviewFinding("", 90), reviewFinding("", 90)
	free.Tier, standard.Tier = "free", "standard"
	record(t, store, free, t0)
	if err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{listAll(t, store)[0].ID}, Actor: "a", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if got := record(t, store, standard, t0.Add(time.Hour)); got != behaviour.OutcomeOpened {
		t.Fatalf("the same signal in the Standard bucket is its own finding: %v", got)
	}
}

func TestProjectSubject_ReadsOneProjectWithItsOwnerAndTier(t *testing.T) {
	store, _ := consoleFixture(t)
	subject, found, err := store.ProjectSubject(context.Background(), "p-cust")
	if err != nil || !found {
		t.Fatalf("found %v err %v", found, err)
	}
	if subject.OwnerID != "u-cust" || subject.OrgID != "o-cust" || subject.ProjectID != "p-cust" || subject.Tier != "free" || subject.AppID != "" {
		t.Fatalf("subject = %+v", subject)
	}
	if _, found, err := store.ProjectSubject(context.Background(), "p-nobody"); found || err != nil {
		t.Fatalf("an unknown project is not found, not an error: %v %v", found, err)
	}
}

func eventActions(t *testing.T, store *Store, reviewID int64) []string {
	t.Helper()
	events, err := store.ListReviewEvents(context.Background(), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range events {
		actions = append(actions, e.Action)
	}
	return actions
}

func TestReviewEvents_OpenedAndDismissedAreWrittenOnceWithTheirEvidence(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	record(t, store, reviewFinding("a1", 75), t0.Add(5*time.Minute))
	id := listAll(t, store)[0].ID
	if got := eventActions(t, store, id); len(got) != 1 || got[0] != "opened" {
		t.Fatalf("a repeat is not a new event: %v", got)
	}
	if err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{id}, Actor: "admin-1", Reason: "checked, it is a CDN", Now: t0.Add(time.Hour), MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	events, _ := store.ListReviewEvents(context.Background(), id)
	if len(events) != 2 || events[1].Action != "dismissed" || events[1].Actor != "admin-1" || events[1].Note != "checked, it is a CDN" {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Evidence["percentOfReference"] != 60 || events[1].Evidence["percentOfReference"] != 75 {
		t.Fatalf("each event snapshots the evidence it saw: %+v", events)
	}
}

func TestReviewEvents_ARefusedDismissalWritesNoEvent(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	_ = store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{999}, Actor: "admin-1", Reason: "x", Now: time.Now(), MuteDays: 14})
	events, err := store.ListReviewEvents(ctx, 999)
	if err != nil || len(events) != 0 {
		t.Fatalf("events %v err %v", events, err)
	}
}

func TestReviewEvents_AreAppendOnlyAndOutliveTheReview(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	id := listAll(t, store)[0].ID
	if _, err := store.seed().ExecContext(ctx, `UPDATE abuse_review_events SET actor = 'x' WHERE review_id = $1`, id); err == nil {
		t.Error("an event may not be changed")
	}
	if _, err := store.seed().ExecContext(ctx, `DELETE FROM abuse_review_events WHERE review_id = $1`, id); err == nil {
		t.Error("an event may not be deleted")
	}
	if _, err := store.seed().ExecContext(ctx, `TRUNCATE abuse_review_events`); err == nil {
		t.Error("the table may not be truncated")
	}
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{id}, Actor: "a", Reason: "r", Now: t0.Add(-200 * 24 * time.Hour), MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneReviews(ctx, t0, 180); err != nil {
		t.Fatal(err)
	}
	if got := eventActions(t, store, id); len(got) != 2 {
		t.Fatalf("pruning the review keeps its events: %v", got)
	}
}

func TestReviews_ListNamesTheOwnerByAddress(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.seed().ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash, role) VALUES ('u-cust', 'owner', 'owner@example.test', 'x', 'user')`); err != nil {
		t.Fatal(err)
	}
	record(t, store, reviewFinding("a1", 60), time.Now())
	if got := listAll(t, store)[0].OwnerEmail; got != "owner@example.test" {
		t.Fatalf("owner email = %q", got)
	}
	record(t, store, reviewFinding("gone", 60), time.Now())
	gone := reviewFinding("gone", 60)
	gone.OwnerID = "u-deleted"
	record(t, store, gone, time.Now())
	for _, r := range listAll(t, store) {
		if r.OwnerID == "u-deleted" && r.OwnerEmail != "" {
			t.Fatalf("a deleted account has no address: %+v", r)
		}
	}
}

func TestRunLedger_KeepsTheLatestRunAndWhenTheFailuresBegan(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if state, err := store.LatestRunState(ctx); err != nil || state.Latest != nil || state.FailingSince != nil {
		t.Fatalf("an empty ledger: %+v %v", state, err)
	}
	runs := []behaviour.Run{
		{StartedAt: t0, EndedAt: t0, Outcome: behaviour.RunOK},
		{StartedAt: t0.Add(5 * time.Minute), EndedAt: t0, Outcome: behaviour.RunFailed, Stage: behaviour.StageHistory, Error: "db down"},
		{StartedAt: t0.Add(10 * time.Minute), EndedAt: t0, Outcome: behaviour.RunFailed, Stage: behaviour.StageRecord, Error: "still down",
			UnmeasuredCount: 3, Unmeasured: []behaviour.Unmeasured{{ProjectID: "p", AppID: "a", AppName: "web", OwnerID: "u"}}},
	}
	for _, run := range runs {
		if err := store.RecordRun(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	state, err := store.LatestRunState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Latest.Stage != behaviour.StageRecord || state.Latest.UnmeasuredCount != 3 || len(state.Latest.Unmeasured) != 1 || state.Latest.Unmeasured[0].AppName != "web" {
		t.Fatalf("latest = %+v", state.Latest)
	}
	if state.FailingSince == nil || !state.FailingSince.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("failing since = %v, want the first failure after the last ok run", state.FailingSince)
	}
	if err := store.RecordRun(ctx, behaviour.Run{StartedAt: t0.Add(15 * time.Minute), EndedAt: t0, Outcome: behaviour.RunOK}); err != nil {
		t.Fatal(err)
	}
	if state, _ = store.LatestRunState(ctx); state.FailingSince != nil {
		t.Fatalf("an ok run ends the failing streak: %v", state.FailingSince)
	}
}

func TestRunLedger_PruneDropsOldRunsOnly(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{now.Add(-30 * 24 * time.Hour), now.Add(-time.Hour)} {
		if err := store.RecordRun(ctx, behaviour.Run{StartedAt: at, EndedAt: at, Outcome: behaviour.RunOK}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PruneReviews(ctx, now, 180); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM behaviour_runs`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("runs left %d, err %v", count, err)
	}
}

func TestReviews_UntriagedKeepsOnlyReviewsWithNoTriageNote(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	record(t, store, reviewFinding("a2", 60), t0)
	all := listAll(t, store)
	if all[0].TriageNote != nil {
		t.Fatalf("a new review has no note: %v", all[0].TriageNote)
	}
	if _, err := store.seed().ExecContext(ctx, `UPDATE abuse_review SET triage_note = 'a CDN' WHERE id = $1`, all[0].ID); err != nil {
		t.Fatal(err)
	}
	untriaged, _, err := store.ListReviews(ctx, "open", true, 0)
	if err != nil || len(untriaged) != 1 || untriaged[0].ID != all[1].ID {
		t.Fatalf("untriaged = %+v %v", untriaged, err)
	}
	every, _, _ := store.ListReviews(ctx, "open", false, 0)
	if len(every) != 2 {
		t.Fatalf("without the filter both are listed: %d", len(every))
	}
	var noted *behaviour.Review
	for i := range every {
		if every[i].TriageNote != nil {
			noted = &every[i]
		}
	}
	if noted == nil || *noted.TriageNote != "a CDN" {
		t.Fatalf("the note is read back: %+v", every)
	}
}

func TestReviews_ListIsLimitedInSQLAndCountsEveryMatch(t *testing.T) {
	store, _ := consoleFixture(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	for i, app := range []string{"a1", "a2", "a3"} {
		record(t, store, reviewFinding(app, 50), t0.Add(time.Duration(i)*time.Minute))
	}

	page, total, err := store.ListReviews(context.Background(), "open", false, 2)

	if err != nil || len(page) != 2 || total != 3 {
		t.Fatalf("page %d total %d err %v; want 2 rows of 3", len(page), total, err)
	}
}

func TestReviews_DismissManyIsAllOrNothing(t *testing.T) {
	store, _ := consoleFixture(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	record(t, store, reviewFinding("a1", 50), t0)
	record(t, store, reviewFinding("a2", 50), t0)
	record(t, store, reviewFinding("a3", 50), t0)
	all := listAll(t, store)
	closed := all[0].ID
	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{closed}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}

	err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{all[1].ID, closed, all[2].ID}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14})

	if !errors.Is(err, behaviour.ErrReviewNotOpen) {
		t.Fatalf("err = %v; want ErrReviewNotOpen", err)
	}
	open, _, _ := store.ListReviews(ctx, behaviour.StatusOpen, false, 0)
	if len(open) != 2 {
		t.Fatalf("%d reviews left open; one refused row must leave the others open", len(open))
	}
	if got := eventActions(t, store, all[1].ID); len(got) != 1 {
		t.Fatalf("a rolled-back dismissal wrote events: %v", got)
	}

	if err := store.DismissReviews(ctx, behaviour.Dismissal{IDs: []int64{all[1].ID, all[2].ID}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if open, _, _ := store.ListReviews(ctx, behaviour.StatusOpen, false, 0); len(open) != 0 {
		t.Fatalf("%d still open after dismissing the rest", len(open))
	}
}

func auditedDismissals(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.db.Query(`SELECT user_id || '|' || ip_address || '|' || resource_id || '|' || details FROM audit_log WHERE action = $1 ORDER BY id`, behaviour.AuditActionDismiss)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

func TestReviews_DismissAuditsEachReviewInIdOrder(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	record(t, store, reviewFinding("a2", 60), t0)
	reviews := listAll(t, store)
	low, high := reviews[0].ID, reviews[1].ID
	if low > high {
		low, high = high, low
	}

	err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{high, low}, Actor: "admin-1", ActorIP: "203.0.113.9", Reason: "checked", Now: t0, MuteDays: 14})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		fmt.Sprintf("admin-1|203.0.113.9|%d|checked", low),
		fmt.Sprintf("admin-1|203.0.113.9|%d|checked", high),
	}
	if got := auditedDismissals(t, store); !reflect.DeepEqual(got, want) {
		t.Fatalf("audit = %v; want one row per review, locked and written in id order %v", got, want)
	}
}

func TestReviews_ARefusedDismissLeavesNoAuditRow(t *testing.T) {
	store := testStore(t)
	t0 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	record(t, store, reviewFinding("a1", 60), t0)
	id := listAll(t, store)[0].ID

	err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{id, 999999}, Actor: "admin-1", Reason: "checked", Now: t0, MuteDays: 14})

	if !errors.Is(err, behaviour.ErrReviewNotOpen) {
		t.Fatalf("err = %v", err)
	}
	if got := auditedDismissals(t, store); len(got) != 0 {
		t.Fatalf("audit = %v; a refused dismissal audits nothing", got)
	}
	if got := listAll(t, store)[0]; got.Status != behaviour.StatusOpen {
		t.Fatalf("status = %s; all or none", got.Status)
	}
}
