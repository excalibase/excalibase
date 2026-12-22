package handler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

func TestBackupHandler_SetterAndGetter(t *testing.T) {
	h := NewBackupHandler(nil)
	if h.Service() != nil {
		t.Error("Service() should be nil when constructed with nil svc")
	}
	// SetScheduler / SetRestoreOrchestrator are nil-tolerant setters.
	h.SetScheduler(nil)
	h.SetRestoreOrchestrator(nil)
}

type failingScheduleStore struct{}

func (failingScheduleStore) UpsertSchedule(context.Context, *domain.BackupSchedule) error {
	return errors.New("dial tcp 10.0.0.9:5432: connection refused")
}
func (failingScheduleStore) ListEnabledSchedules(context.Context) ([]domain.BackupSchedule, error) {
	return nil, nil
}
func (failingScheduleStore) GetSchedule(context.Context, string) (*domain.BackupSchedule, error) {
	return nil, nil
}
func (failingScheduleStore) DeleteSchedule(context.Context, string) error { return nil }

// A valid schedule that cannot be stored is our failure, told without detail.
func TestBackupHandler_UpsertSchedule_StoreFailureIsOurs(t *testing.T) {
	h := NewBackupHandler(nil)
	h.SetScheduler(service.NewBackupScheduler(service.BackupSchedulerConfig{Schedules: failingScheduleStore{}}))
	r := chi.NewRouter()
	r.Post("/api/backup/{projectId}/schedule", h.UpsertSchedule)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/backup/proj-b/schedule", bytes.NewReader([]byte(`{"cron":"0 2 * * *","enabled":true}`))))
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "10.0.0.9") {
		t.Errorf("got %d %s, want 500 without the cause", w.Code, w.Body.String())
	}
}

func TestBackupHandler_UpsertSchedule_Validation(t *testing.T) {
	h := NewBackupHandler(nil)
	r := chi.NewRouter()
	r.Route("/api/backup/{projectId}", func(r chi.Router) {
		r.Post("/schedule", h.UpsertSchedule)
		r.Delete("/schedule", h.DeleteSchedule)
	})

	// Bad JSON → 400.
	req := httptest.NewRequest("POST", "/api/backup/proj-b/schedule", bytes.NewReader([]byte("{bad")))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("bad json: got %d", w.Code)
	}

	// Missing cron → 400.
	req = httptest.NewRequest("POST", "/api/backup/proj-b/schedule", bytes.NewReader([]byte(`{"retentionDays":7}`)))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("missing cron: got %d", w.Code)
	}

	// A schedule outside the one format every route takes → 400, with the rule.
	for _, cron := range []string{"0 0 2 * * *", "*/5 * * * *", "@every 1m"} {
		req = httptest.NewRequest("POST", "/api/backup/proj-b/schedule", bytes.NewReader([]byte(`{"cron":"`+cron+`","enabled":true}`)))
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "backup schedule") {
			t.Errorf("%q: got %d %s, want 400 naming the rule", cron, w.Code, w.Body.String())
		}
	}

	// Valid body but nil scheduler → 503.
	req = httptest.NewRequest("POST", "/api/backup/proj-b/schedule", bytes.NewReader([]byte(`{"cron":"0 2 * * *","enabled":true}`)))
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("nil scheduler upsert: got %d", w.Code)
	}

	// DeleteSchedule with nil scheduler → 503.
	req = httptest.NewRequest("DELETE", "/api/backup/proj-b/schedule", nil)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("nil scheduler delete: got %d", w.Code)
	}
}

// EXC-1074: a hosted database is backed up by its operator, not by this table, so the schedule is fixed there; a
// self-hosted install sets its own.
func backupScheduleRouter(h *BackupHandler) *chi.Mux {
	r := chi.NewRouter()
	r.Route("/api/backup/{projectId}", h.Routes)
	return r
}

func postBackupSchedule(r *chi.Mux, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/api/backup/proj-b/schedule", bytes.NewReader([]byte(body))))
	return w
}

func hostedScheduleHandler(t *testing.T, hosted bool) (*BackupHandler, *recordingScheduleStore) {
	t.Helper()
	store := &recordingScheduleStore{}
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := instances.Create(&domain.DatabaseInstance{ProjectID: "proj-b", Tier: domain.Standard}); err != nil {
		t.Fatal(err)
	}
	h := NewBackupHandler(service.NewBackupServiceWithAdapters(instances, nil, ""))
	h.SetScheduler(service.NewBackupScheduler(service.BackupSchedulerConfig{Schedules: store}))
	h.SetHosted(hosted)
	return h, store
}

const hostedScheduleRefusal = "Backups run once a day and are kept 7 days; the schedule cannot be changed on this plan."

func deleteBackupSchedule(r *chi.Mux) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/backup/proj-b/schedule", nil))
	return w
}

func TestBackupHandler_UpsertSchedule_HostedAnswers409AndWritesNothing(t *testing.T) {
	h, store := hostedScheduleHandler(t, true)
	r := backupScheduleRouter(h)
	for name, body := range map[string]string{
		"the plan's own": `{"cron":"0 2 * * *","retentionDays":7,"enabled":true}`,
		"another hour":   `{"cron":"0 5 * * *","retentionDays":3,"enabled":false}`,
		"hourly":         `{"cron":"0 * * * *","retentionDays":30,"enabled":true}`,
		"retention -1":   `{"cron":"0 5 * * *","retentionDays":-1,"enabled":true}`,
	} {
		w := postBackupSchedule(r, body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), hostedScheduleRefusal) {
			t.Errorf("%s: got %d %s, want 409 saying why", name, w.Code, w.Body.String())
		}
	}
	if len(store.saved) != 0 {
		t.Errorf("a refused schedule was saved: %+v", store.saved)
	}
}

func TestBackupHandler_DeleteSchedule_HostedAnswers409AndDeletesNothing(t *testing.T) {
	h, store := hostedScheduleHandler(t, true)
	w := deleteBackupSchedule(backupScheduleRouter(h))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), hostedScheduleRefusal) {
		t.Errorf("got %d %s, want 409 saying why", w.Code, w.Body.String())
	}
	if len(store.deleted) != 0 {
		t.Errorf("a refused delete removed %v", store.deleted)
	}
}

func TestBackupHandler_Schedule_SelfHostedStillRegistersAndRemoves(t *testing.T) {
	h, store := hostedScheduleHandler(t, false)
	r := backupScheduleRouter(h)
	if w := postBackupSchedule(r, `{"cron":"0 * * * *","retentionDays":90,"enabled":true}`); w.Code != http.StatusOK {
		t.Fatalf("self-hosted: got %d %s", w.Code, w.Body.String())
	}
	if w := postBackupSchedule(r, `{"cron":"0 2 * * *","enabled":true}`); w.Code != http.StatusOK {
		t.Fatalf("self-hosted, retention left out: got %d %s", w.Code, w.Body.String())
	}
	if len(store.saved) != 2 || store.saved[0].RetentionDays != 90 {
		t.Errorf("saved %+v", store.saved)
	}
	if w := deleteBackupSchedule(r); w.Code != http.StatusNoContent || len(store.deleted) != 1 {
		t.Errorf("self-hosted delete: got %d, removed %v", w.Code, store.deleted)
	}
}

func TestBackupHandler_UpsertSchedule_NoDaysOfRetentionIs400OnSelfHosted(t *testing.T) {
	h, store := hostedScheduleHandler(t, false)
	r := backupScheduleRouter(h)
	for _, days := range []string{"0", "-1"} {
		w := postBackupSchedule(r, `{"cron":"0 2 * * *","retentionDays":`+days+`,"enabled":true}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "retention") {
			t.Errorf("retention %s: got %d %s, want 400 naming it", days, w.Code, w.Body.String())
		}
	}
	if len(store.saved) != 0 {
		t.Errorf("a refused schedule was saved: %+v", store.saved)
	}
}

type recordingScheduleStore struct {
	failingScheduleStore
	saved   []domain.BackupSchedule
	deleted []string
}

func (r *recordingScheduleStore) UpsertSchedule(_ context.Context, s *domain.BackupSchedule) error {
	r.saved = append(r.saved, *s)
	return nil
}

func (r *recordingScheduleStore) DeleteSchedule(_ context.Context, projectID string) error {
	r.deleted = append(r.deleted, projectID)
	return nil
}
