package abusetriage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

const reportPath = "/triage/reviews/7/report"

type fakeStore struct {
	queue    []QueueItem
	facts    Facts
	factsErr error
	saved    Saved
	saveErr  error
	saveCall struct {
		id     int64
		report Report
		growth float64
		cap    int
	}
	runs   []Run
	runErr error
	listed int
}

func (f *fakeStore) Queue(_ context.Context, _ float64, limit int) ([]QueueItem, error) {
	f.listed = limit
	return f.queue, nil
}

func (f *fakeStore) Facts(context.Context, int64) (Facts, error) { return f.facts, f.factsErr }

func (f *fakeStore) SaveReport(_ context.Context, id int64, report Report, growth float64, _ time.Time, dailyCap int) (Saved, error) {
	f.saveCall.id, f.saveCall.report, f.saveCall.growth, f.saveCall.cap = id, report, growth, dailyCap
	return f.saved, f.saveErr
}

func (f *fakeStore) RecordTriageRun(_ context.Context, run Run) error {
	f.runs = append(f.runs, run)
	return f.runErr
}

func newRouter(store Store) http.Handler { return newRouterWith(store, nil) }

func newRouterWith(store Store, notifier Notifier) http.Handler {
	h, err := NewHandler(store, Config{GrowthFactor: 2, DailyCap: 1000, Now: func() time.Time { return contextNow }, Notifier: notifier, OwnerRefKey: testOwnerKey})
	if err != nil {
		panic(err)
	}
	router := chi.NewRouter()
	router.Route("/triage", func(r chi.Router) { h.Routes(r, passThrough, passThrough) })
	return router
}

func passThrough(next http.Handler) http.Handler { return next }

func call(router http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	var reader *bytes.Reader
	if raw, ok := body.([]byte); ok {
		reader = bytes.NewReader(raw)
	} else {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(method, path, reader))
	return rec
}

func TestQueue_ListsIdsAndNumbersOnly(t *testing.T) {
	store := &fakeStore{queue: []QueueItem{{ID: 3, Signal: "relay_symmetry", Peak: 70, LastSeen: contextNow, Retriage: true}}}
	rec := call(newRouter(store), http.MethodGet, "/triage/queue?limit=3", nil)
	if rec.Code != http.StatusOK || store.listed != 3 {
		t.Fatalf("code %d, limit %d", rec.Code, store.listed)
	}
	var got struct{ Items []map[string]any }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got.Items) != 1 {
		t.Fatalf("body %s err %v", rec.Body, err)
	}
	for key := range got.Items[0] {
		switch key {
		case "id", "signal", "peak", "lastSeen", "retriage":
		default:
			t.Fatalf("the queue may carry only ids and numbers, found %q", key)
		}
	}
}

func TestQueue_LimitIsBounded(t *testing.T) {
	for query, want := range map[string]int{"": defaultQueueLimit, "?limit=2": 2, "?limit=9999": maxQueueLimit} {
		store := &fakeStore{}
		call(newRouter(store), http.MethodGet, "/triage/queue"+query, nil)
		if store.listed != want {
			t.Errorf("%q: limit %d, want %d", query, store.listed, want)
		}
	}
	for _, query := range []string{"?limit=0", "?limit=-1", "?limit=abc"} {
		if rec := call(newRouter(&fakeStore{}), http.MethodGet, "/triage/queue"+query, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%q answered %d", query, rec.Code)
		}
	}
}

func TestContext_ReturnsTheRedactedView(t *testing.T) {
	store := &fakeStore{facts: sampleFacts()}
	rec := call(newRouter(store), http.MethodGet, "/triage/reviews/7/context", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	for _, canary := range []string{"usr-secret-id", "canary.local", "app-secret-id"} {
		if strings.Contains(rec.Body.String(), canary) {
			t.Fatalf("%q leaked: %s", canary, rec.Body)
		}
	}
}

func TestContext_OwnerRefIsKeyedWithTheConfiguredKey(t *testing.T) {
	rec := call(newRouter(&fakeStore{facts: sampleFacts()}), http.MethodGet, "/triage/reviews/7/context", nil)
	var view ContextView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if want := ownerRef(testOwnerKey, sampleFacts().OwnerID); view.OwnerRef != want {
		t.Fatalf("ownerRef %q, want the HMAC under the configured key %q", view.OwnerRef, want)
	}
}

func TestContext_RefusesABadIDAndAnUnknownReview(t *testing.T) {
	if rec := call(newRouter(&fakeStore{}), http.MethodGet, "/triage/reviews/abc/context", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("a non-number id: %d", rec.Code)
	}
	if rec := call(newRouter(&fakeStore{}), http.MethodGet, "/triage/reviews/0/context", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("a zero id: %d", rec.Code)
	}
	if rec := call(newRouter(&fakeStore{factsErr: ErrNotFound}), http.MethodGet, "/triage/reviews/9/context", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown review: %d", rec.Code)
	}
}

func TestContext_AStoreFailureNeverShowsItsText(t *testing.T) {
	rec := call(newRouter(&fakeStore{factsErr: errors.New("pq: password authentication failed for user admin")}), http.MethodGet, "/triage/reviews/9/context", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("code %d body %s", rec.Code, rec.Body)
	}
}

func TestReport_StoresAValidReportAndAnswers201(t *testing.T) {
	store := &fakeStore{saved: Saved{ID: 5}}
	rec := call(newRouter(store), http.MethodPost, reportPath, validReport())
	if rec.Code != http.StatusCreated || store.saveCall.id != 7 || store.saveCall.cap != 1000 || store.saveCall.growth != 2 {
		t.Fatalf("code %d call %+v", rec.Code, store.saveCall)
	}
}

func TestReport_ARetryIsIdempotent(t *testing.T) {
	rec := call(newRouter(&fakeStore{saved: Saved{ID: 5, Duplicate: true}}), http.MethodPost, reportPath, validReport())
	if rec.Code != http.StatusOK {
		t.Fatalf("a duplicate answers 200, got %d", rec.Code)
	}
}

func TestReport_StatusMapping(t *testing.T) {
	cases := map[string]struct {
		err  error
		want int
	}{
		"review closed meanwhile": {ErrNotOpen, http.StatusConflict},
		"unknown review":          {ErrNotFound, http.StatusNotFound},
		"daily cap":               {ErrDailyCap, http.StatusTooManyRequests},
		"store failure":           {errors.New("boom"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			rec := call(newRouter(&fakeStore{saveErr: c.err}), http.MethodPost, reportPath, validReport())
			if rec.Code != c.want {
				t.Fatalf("got %d, want %d", rec.Code, c.want)
			}
		})
	}
}

func TestReport_RefusesWhatTheSchemaRefusesAndStoresNothing(t *testing.T) {
	store := &fakeStore{}
	bad := validReport()
	bad.Verdict = "suspend"
	if rec := call(newRouter(store), http.MethodPost, reportPath, bad); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("schema violation: %d", rec.Code)
	}
	if store.saveCall.id != 0 {
		t.Fatal("nothing may be stored for an invalid report")
	}
}

func TestReport_RefusesUnknownFieldsAndBrokenJSON(t *testing.T) {
	router := newRouter(&fakeStore{})
	withExtra := []byte(`{"model":"m","verdict":"unclear","family":"unknown","confidence":"low","basis":"none","summary":"x","sources":[],"action":"suspend"}`)
	if rec := call(router, http.MethodPost, reportPath, withExtra); rec.Code != http.StatusBadRequest {
		t.Fatalf("an unknown field: %d", rec.Code)
	}
	if rec := call(router, http.MethodPost, reportPath, []byte(`{`)); rec.Code != http.StatusBadRequest {
		t.Fatalf("broken json: %d", rec.Code)
	}
}

func TestReport_ANameSearchCapIsReported(t *testing.T) {
	store := &fakeStore{saved: Saved{ID: 1}}
	report := validReport()
	report.Basis = BasisNameSearch
	rec := call(newRouter(store), http.MethodPost, reportPath, report)
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["capped"] != true || store.saveCall.report.Verdict != VerdictUnclear {
		t.Fatalf("capped answer %v stored %+v", got, store.saveCall.report)
	}
}

func validRun() Run {
	return Run{StartedAt: contextNow.Add(-5 * time.Minute), FinishedAt: contextNow, Seen: 5, Reported: 4, Errors: 1, Outcome: RunOK}
}

func TestRuns_RecordsAHeartbeat(t *testing.T) {
	store := &fakeStore{}
	rec := call(newRouter(store), http.MethodPost, "/triage/runs", validRun())
	if rec.Code != http.StatusCreated || len(store.runs) != 1 {
		t.Fatalf("code %d runs %d", rec.Code, len(store.runs))
	}
}

func TestRuns_RefusesNonsense(t *testing.T) {
	cases := map[string]func(*Run){
		"finished before started":             func(r *Run) { r.FinishedAt = r.StartedAt.Add(-time.Second) },
		"negative count":                      func(r *Run) { r.Seen = -1 },
		"huge count":                          func(r *Run) { r.Reported = 1_000_000 },
		"unknown outcome":                     func(r *Run) { r.Outcome = "fine" },
		"error text too long":                 func(r *Run) { r.Error = strings.Repeat("e", maxRunError+1) },
		"a run from the future":               func(r *Run) { r.FinishedAt = contextNow.Add(time.Hour) },
		"an error outcome without text":       func(r *Run) { r.Outcome, r.Error = RunError, "" },
		"an invisible character in the error": func(r *Run) { r.Outcome, r.Error = RunError, "boom\u202e" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{}
			run := validRun()
			mutate(&run)
			if rec := call(newRouter(store), http.MethodPost, "/triage/runs", run); rec.Code != http.StatusUnprocessableEntity || len(store.runs) != 0 {
				t.Fatalf("code %d, stored %d", rec.Code, len(store.runs))
			}
		})
	}
}
