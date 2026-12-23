package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// fakeMigrations answers what the test set and keeps the request it was given.
type fakeMigrations struct {
	answer  *domain.MigrationRecord
	err     error
	seen    domain.MigrationRequest
	records []domain.MigrationRecord
}

func (f *fakeMigrations) ApplyMigration(_ context.Context, _ string, req domain.MigrationRequest) (*domain.MigrationRecord, error) {
	f.seen = req
	return f.answer, f.err
}

func (f *fakeMigrations) ListMigrations(context.Context, string) ([]domain.MigrationRecord, error) {
	return f.records, f.err
}

func (f *fakeMigrations) GetMigration(_ context.Context, _, id string) (*domain.MigrationRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	for i := range f.records {
		if f.records[i].ID == id {
			return &f.records[i], nil
		}
	}
	return nil, service.ErrMigrationNotFound
}

func (f *fakeMigrations) PlanMigrations(context.Context, string, []domain.MigrationRequest) ([]domain.MigrationPlanItem, error) {
	return nil, f.err
}

func migrationRouter(f *fakeMigrations) chi.Router {
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/migrations", newMigrationHandlerFor(f).Routes)
	return router
}

func aRunningRecord() *domain.MigrationRecord {
	beat := &domain.UTCTime{Time: time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)}
	return &domain.MigrationRecord{ID: "mig-1", ProjectID: "p", SQL: "select 1", Status: "RUNNING", StartedAt: beat, HeartbeatAt: beat, Replica: "provisioning-abc", Atomic: true}
}

func postMigration(router chi.Router, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/provision/p/migrations/", strings.NewReader(`{"sql":"select 1"}`))
	for k, v := range header {
		req.Header[k] = v
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestMigrationApply_ARunningRecordIs202WithALocationAndNoInternals(t *testing.T) {
	f := &fakeMigrations{answer: aRunningRecord()}
	w := postMigration(migrationRouter(f), nil)
	if w.Code != http.StatusAccepted {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
	if loc := w.Header().Get("Location"); loc != "/api/provision/p/migrations/mig-1" {
		t.Fatalf("Location %q", loc)
	}
	for _, leaked := range []string{"provisioning-abc", "heartbeatAt", "replica", "atomic"} {
		if strings.Contains(w.Body.String(), leaked) {
			t.Fatalf("the answer shows %q: %s", leaked, w.Body)
		}
	}
	var got domain.MigrationRecord
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Status != "RUNNING" || got.ID != "mig-1" || got.StartedAt == nil {
		t.Fatalf("body %s err=%v", w.Body, err)
	}
}

func TestMigrationApply_AFinalRecordIsStill200(t *testing.T) {
	done := aRunningRecord()
	done.Status = "APPLIED"
	w := postMigration(migrationRouter(&fakeMigrations{answer: done}), nil)
	if w.Code != http.StatusOK || w.Header().Get("Location") != "" {
		t.Fatalf("got %d, Location %q", w.Code, w.Header().Get("Location"))
	}
}

func TestMigrationApply_PreferRespondAsyncAndTheIdempotencyKeyReachTheService(t *testing.T) {
	f := &fakeMigrations{answer: aRunningRecord()}
	router := migrationRouter(f)
	postMigration(router, http.Header{"Prefer": {"respond-async"}, "Idempotency-Key": {"k-1"}})
	if !f.seen.Async || f.seen.IdempotencyKey != "k-1" {
		t.Fatalf("service saw %+v", f.seen)
	}
	postMigration(router, nil)
	if f.seen.Async || f.seen.IdempotencyKey != "" {
		t.Fatalf("a plain request was read as async: %+v", f.seen)
	}
}

func TestMigrationApply_TooManyRunsIs503WithRetryAfter(t *testing.T) {
	w := postMigration(migrationRouter(&fakeMigrations{err: service.ErrMigrationTooManyRuns}), nil)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}

func TestMigrationGet_AnswersTheRecordAndAnUnknownIDIs404(t *testing.T) {
	f := &fakeMigrations{records: []domain.MigrationRecord{*aRunningRecord()}}
	router := migrationRouter(f)
	ok := doRequest(router, "GET", "/api/provision/p/migrations/mig-1", "")
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), `"status":"RUNNING"`) || strings.Contains(ok.Body.String(), "provisioning-abc") {
		t.Fatalf("got %d %s", ok.Code, ok.Body)
	}
	missing := doRequest(router, "GET", "/api/provision/p/migrations/nope", "")
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), "migration not found") {
		t.Fatalf("got %d %s", missing.Code, missing.Body)
	}
}

func TestMigrationList_ShowsRunningWithoutInternals(t *testing.T) {
	f := &fakeMigrations{records: []domain.MigrationRecord{*aRunningRecord()}}
	w := doRequest(migrationRouter(f), "GET", "/api/provision/p/migrations/", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "RUNNING") || strings.Contains(w.Body.String(), "provisioning-abc") {
		t.Fatalf("got %d %s", w.Code, w.Body)
	}
}
