//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/abusetriage"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
)

const (
	triageGrowth = 2.0
	triageCap    = 1000
)

var triageNow = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func triageReport() abusetriage.Report {
	return abusetriage.Report{
		Model: "stub", Verdict: abusetriage.VerdictLikelyAbuse, Family: "vless-ws", Confidence: abusetriage.ConfidenceHigh,
		Basis: abusetriage.BasisImageLink, Summary: "xray with a VLESS inbound", Sources: []string{"https://github.com/acme/vless"},
	}
}

func openReview(t *testing.T, store *Store, app string, peak float64) int64 {
	t.Helper()
	record(t, store, reviewFinding(app, peak), triageNow)
	for _, review := range listAll(t, store) {
		if review.AppID == app && review.Status == "open" {
			return review.ID
		}
	}
	t.Fatalf("no open review for %s", app)
	return 0
}

func save(t *testing.T, store *Store, id int64, report abusetriage.Report) (abusetriage.Saved, error) {
	t.Helper()
	return store.SaveReport(context.Background(), id, report, triageGrowth, triageNow, triageCap)
}

func TestTriage_QueueHoldsOpenReviewsWithoutAReport(t *testing.T) {
	store := testStore(t)
	first := openReview(t, store, "a1", 60)
	second := openReview(t, store, "a2", 60)
	if _, err := save(t, store, first, triageReport()); err != nil {
		t.Fatal(err)
	}
	items, err := store.Queue(context.Background(), triageGrowth, 10)
	if err != nil || len(items) != 1 || items[0].ID != second || items[0].Retriage {
		t.Fatalf("queue %+v err %v", items, err)
	}
}

func TestTriage_QueueIsBoundedAndSkipsClosedReviews(t *testing.T) {
	store := testStore(t)
	for _, app := range []string{"a1", "a2", "a3"} {
		openReview(t, store, app, 60)
	}
	closed := openReview(t, store, "a4", 60)
	if err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{closed}, Actor: "admin", Reason: "fine", Now: triageNow, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	items, err := store.Queue(context.Background(), triageGrowth, 2)
	if err != nil || len(items) != 2 {
		t.Fatalf("limit 2 gave %d, err %v", len(items), err)
	}
	all, _ := store.Queue(context.Background(), triageGrowth, 10)
	for _, item := range all {
		if item.ID == closed {
			t.Fatal("a dismissed review is not queued")
		}
	}
}

func TestTriage_APeakThatGrewABucketIsQueuedAgain(t *testing.T) {
	store := testStore(t)
	id := openReview(t, store, "a1", 40)
	if _, err := save(t, store, id, triageReport()); err != nil {
		t.Fatal(err)
	}
	record(t, store, reviewFinding("a1", 50), triageNow.Add(time.Minute))
	if items, _ := store.Queue(context.Background(), triageGrowth, 10); len(items) != 0 {
		t.Fatalf("the same bucket is not triaged again: %+v", items)
	}
	record(t, store, reviewFinding("a1", 130), triageNow.Add(2*time.Minute))
	items, _ := store.Queue(context.Background(), triageGrowth, 10)
	if len(items) != 1 || !items[0].Retriage {
		t.Fatalf("a doubled peak is queued again: %+v", items)
	}
}

func TestTriage_SaveWritesTheNoteAndNeverChangesTheStatus(t *testing.T) {
	store := testStore(t)
	id := openReview(t, store, "a1", 60)
	saved, err := save(t, store, id, triageReport())
	if err != nil || saved.Duplicate || saved.ID == 0 || saved.Signal != "relay_symmetry" {
		t.Fatalf("saved %+v err %v", saved, err)
	}
	reviews, _, _ := store.ListReviews(context.Background(), "open", false, 0)
	if len(reviews) != 1 || reviews[0].TriageNote == nil || *reviews[0].TriageNote == "" {
		t.Fatalf("the review carries the note: %+v", reviews)
	}
	if reviews[0].Status != "open" {
		t.Fatalf("a report must not close the review: %s", reviews[0].Status)
	}
	events, _ := store.ListReviewEvents(context.Background(), id)
	for _, event := range events {
		if event.Action != behaviour.EventOpened {
			t.Fatalf("a report writes no review event: %+v", events)
		}
	}
}

func TestTriage_ARetriedReportIsADuplicate(t *testing.T) {
	store := testStore(t)
	id := openReview(t, store, "a1", 60)
	first, _ := save(t, store, id, triageReport())
	again, err := save(t, store, id, triageReport())
	if err != nil || !again.Duplicate || again.ID != first.ID {
		t.Fatalf("first %+v again %+v err %v", first, again, err)
	}
}

func TestTriage_RefusesAClosedOrUnknownReview(t *testing.T) {
	store := testStore(t)
	id := openReview(t, store, "a1", 60)
	if err := store.DismissReviews(context.Background(), behaviour.Dismissal{IDs: []int64{id}, Actor: "admin", Reason: "fine", Now: triageNow, MuteDays: 14}); err != nil {
		t.Fatal(err)
	}
	if _, err := save(t, store, id, triageReport()); !errors.Is(err, abusetriage.ErrNotOpen) {
		t.Fatalf("closed review: %v", err)
	}
	if _, err := save(t, store, 99999, triageReport()); !errors.Is(err, abusetriage.ErrNotFound) {
		t.Fatalf("unknown review: %v", err)
	}
}

func TestTriage_TheDailyCapStopsNewReportsButNotARetry(t *testing.T) {
	store := testStore(t)
	first := openReview(t, store, "a1", 60)
	second := openReview(t, store, "a2", 60)
	if _, err := store.SaveReport(context.Background(), first, triageReport(), triageGrowth, triageNow, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveReport(context.Background(), second, triageReport(), triageGrowth, triageNow, 1); !errors.Is(err, abusetriage.ErrDailyCap) {
		t.Fatalf("over the cap: %v", err)
	}
	if saved, err := store.SaveReport(context.Background(), first, triageReport(), triageGrowth, triageNow, 1); err != nil || !saved.Duplicate {
		t.Fatalf("a retry at the cap: %+v %v", saved, err)
	}
}

func TestTriage_ReportsAreAppendOnly(t *testing.T) {
	store := testStore(t)
	id := openReview(t, store, "a1", 60)
	if _, err := save(t, store, id, triageReport()); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`UPDATE abuse_triage SET verdict = 'unclear'`, `DELETE FROM abuse_triage`, `TRUNCATE abuse_triage`} {
		if _, err := store.db.ExecContext(context.Background(), statement); err == nil {
			t.Errorf("%s must be refused", statement)
		}
	}
}

func TestTriage_FactsHoldNamesAndNeverValues(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO users (id, username, email, password_hash) VALUES ('u-cust', 'cust', 'cust@gmail.com', 'x')`); err != nil {
		t.Fatal(err)
	}
	doc := `{"image":"ghcr.io/acme/vless:1","port":8080,"internalPorts":[{"port":9000,"protocol":"tcp"}],
		"env":[{"name":"UUID","kind":"literal","value":"canary-value"},{"name":"TOKEN","kind":"secret","secret":{"name":"canary-secret"}}]}`
	seedDatabaseRow(t, store, "p-cust")
	if _, err := store.seed().ExecContext(ctx, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('p-cust', 'a1', 'web', 'running', $1)`, doc); err != nil {
		t.Fatal(err)
	}
	id := openReview(t, store, "a1", 60)
	facts, err := store.Facts(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if facts.OwnerEmail != "cust@gmail.com" || facts.OwnerCreatedAt == nil || facts.App == nil || facts.App.Image != "ghcr.io/acme/vless:1" {
		t.Fatalf("facts %+v", facts)
	}
	if len(facts.App.EnvNames) != 2 || len(facts.App.Ports) != 2 {
		t.Fatalf("names and ports: %+v", facts.App)
	}
	if _, err := store.Facts(ctx, 99999); !errors.Is(err, abusetriage.ErrNotFound) {
		t.Fatalf("unknown review: %v", err)
	}
}

func TestTriage_FactsOfADeletedAppKeepTheAppID(t *testing.T) {
	store := testStore(t)
	id := openReview(t, store, "gone", 60)
	facts, err := store.Facts(context.Background(), id)
	if err != nil || facts.AppID != "gone" || facts.App != nil {
		t.Fatalf("facts %+v err %v", facts, err)
	}
}

func TestTriage_RecordTriageRunKeepsAHeartbeat(t *testing.T) {
	store := testStore(t)
	run := abusetriage.Run{StartedAt: triageNow.Add(-time.Minute), FinishedAt: triageNow, Seen: 3, Reported: 2, Errors: 1, Outcome: abusetriage.RunOK}
	if err := store.RecordTriageRun(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.db.QueryRowContext(context.Background(), `SELECT count(*) FROM abuse_triage_runs WHERE seen = 3`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("count %d err %v", count, err)
	}
}

// A report never closes a review, so many reported open reviews must not hide a newer one.
func TestTriage_ManyReportedReviewsNeverHideANewOne(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `INSERT INTO abuse_review (owner_id, app_id, signal, first_seen, last_seen, peak, evidence)
		SELECT 'u' || n, 'a' || n, 'relay_symmetry', $1, $1, 40, '{}' FROM generate_series(1, 1005) n`, triageNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO abuse_triage (review_id, owner_id, app_id, bucket, signal, peak_bucket, at, model, verdict, family, confidence, basis, summary)
		SELECT id, owner_id, app_id, bucket, signal, 5, $1, 'm', 'unclear', 'unknown', 'low', 'none', 's' FROM abuse_review`, triageNow); err != nil {
		t.Fatal(err)
	}
	fresh := openReview(t, store, "brand-new", 40)
	items, err := store.Queue(ctx, triageGrowth, 5)
	if err != nil || len(items) != 1 || items[0].ID != fresh {
		t.Fatalf("the new review must be queued: %+v err %v", items, err)
	}
}

func TestTriage_FactsKeepEnvValuesOutOfTheStoreRead(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	doc := `{"image":"img","port":80,"env":[{"name":"A","kind":"literal","value":"canary-value"}]}`
	seedDatabaseRow(t, store, "p-cust")
	if _, err := store.seed().ExecContext(ctx, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('p-cust', 'a1', 'web', 'running', $1)`, doc); err != nil {
		t.Fatal(err)
	}
	app, err := store.appFacts(ctx, "p-cust", "a1")
	if err != nil || app == nil || len(app.EnvNames) != 1 || app.EnvNames[0] != "A" || app.Image != "img" || len(app.Ports) != 1 {
		t.Fatalf("app %+v err %v", app, err)
	}
}
