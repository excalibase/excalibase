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

// EXC-1045: on the hosted platform a saved schedule is held to the plan's limit; a self-hosted install is not.
func backupScheduleRouter(h *BackupHandler) *chi.Mux {
	r := chi.NewRouter()
	r.Post("/api/backup/{projectId}/schedule", h.UpsertSchedule)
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

func TestBackupHandler_UpsertSchedule_HostedRefusesMoreThanThePlanAllows(t *testing.T) {
	h, store := hostedScheduleHandler(t, true)
	r := backupScheduleRouter(h)
	for name, body := range map[string]string{
		"30 days":      `{"cron":"0 2 * * *","retentionDays":30,"enabled":true}`,
		"hourly":       `{"cron":"0 * * * *","retentionDays":7,"enabled":true}`,
		"@hourly":      `{"cron":"@hourly","retentionDays":7,"enabled":true}`,
		"twice a day":  `{"cron":"0 2,14 * * *","retentionDays":7,"enabled":true}`,
		"365 and 6-hr": `{"cron":"0 */6 * * *","retentionDays":365,"enabled":true}`,
	} {
		if w := postBackupSchedule(r, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d %s, want 400", name, w.Code, w.Body.String())
		}
	}
	if len(store.saved) != 0 {
		t.Errorf("a refused schedule was saved: %+v", store.saved)
	}
	// The control: a daily schedule kept 7 days, and one that leaves the retention out, are saved; the latter as 7.
	if w := postBackupSchedule(r, `{"cron":"0 2 * * *","retentionDays":7,"enabled":true}`); w.Code != http.StatusOK {
		t.Fatalf("control: got %d %s", w.Code, w.Body.String())
	}
	if w := postBackupSchedule(r, `{"cron":"0 2 * * *","enabled":true}`); w.Code != http.StatusOK {
		t.Fatalf("no retention: got %d %s", w.Code, w.Body.String())
	}
	if len(store.saved) != 2 || store.saved[1].RetentionDays != 7 {
		t.Errorf("saved %+v, want two schedules and a retention settled to 7", store.saved)
	}
}

func TestBackupHandler_UpsertSchedule_SelfHostedKeepsTodaysLimits(t *testing.T) {
	h, store := hostedScheduleHandler(t, false)
	if w := postBackupSchedule(backupScheduleRouter(h), `{"cron":"0 * * * *","retentionDays":90,"enabled":true}`); w.Code != http.StatusOK {
		t.Fatalf("self-hosted: got %d %s", w.Code, w.Body.String())
	}
	if len(store.saved) != 1 || store.saved[0].RetentionDays != 90 {
		t.Errorf("saved %+v", store.saved)
	}
}

type recordingScheduleStore struct {
	failingScheduleStore
	saved []domain.BackupSchedule
}

func (r *recordingScheduleStore) UpsertSchedule(_ context.Context, s *domain.BackupSchedule) error {
	r.saved = append(r.saved, *s)
	return nil
}
