package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// roomlessAdapter is a MySQL adapter whose backups find no disk (EXC-1108).
type roomlessAdapter struct {
	windowedAdapter
	refusal error
}

func (a roomlessAdapter) RequireBackupRoom(context.Context, *domain.DatabaseInstance) error {
	return a.refusal
}
func (roomlessAdapter) InPlaceRecoveryTarget(context.Context, *domain.DatabaseInstance, domain.RestoreRequest) (map[string]interface{}, error) {
	return nil, nil
}
func (roomlessAdapter) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	return "", nil
}
func (roomlessAdapter) StopWrites(context.Context, *domain.DatabaseInstance) error     { return nil }
func (roomlessAdapter) DatabaseAnswers(context.Context, *domain.DatabaseInstance) bool { return true }
func (roomlessAdapter) ResumeWrites(context.Context, *domain.DatabaseInstance) error   { return nil }
func (roomlessAdapter) ReplaceDatabase(context.Context, *domain.DatabaseInstance, map[string]interface{}) error {
	return nil
}

func roomRouter(t *testing.T, refusal error) (*chi.Mux, *fakeRestoreJobStoreForHandler) {
	t.Helper()
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	svc := service.NewBackupService(store, k8s.NewMockClient(), dir, testBackupStorage())
	svc.SetOrgProjectCapacity(roomyPlan{})
	svc.RegisterEngineAdapter(domain.ModeK8s, domain.MySQL, roomlessAdapter{
		windowedAdapter: windowedAdapter{window: service.RestoreWindow{
			Earliest: time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC), Latest: time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC),
		}}, refusal: refusal})
	enabled := true
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: "my1", OrgID: "o", DBType: domain.MySQL, DeploymentMode: domain.ModeK8s, Status: "ACTIVE", BackupEnabled: &enabled,
	}); err != nil {
		t.Fatal(err)
	}
	jobs := &fakeRestoreJobStoreForHandler{}
	orch := service.NewRestoreOrchestrator(service.RestoreOrchestratorConfig{Jobs: jobs, Slots: unmeteredSlots{}})
	orch.SetSteps([]service.RestoreStep{{Name: "noop", Run: func(context.Context, *domain.RestoreJob) error { return nil }}})
	h := NewBackupHandler(svc)
	h.SetRestoreOrchestrator(orch)
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/backup", func(r chi.Router) {
		h.Routes(r)
		r.Post("/copy", h.Copy)
	})
	return router, jobs
}

func TestBackupRoutesRefuseAtOnceWithoutDiskRoom(t *testing.T) {
	routes := map[string]struct {
		path, body string
		want       error
	}{
		"a backup":            {"trigger", ``, service.ErrNoRoomForBackup},
		"an in-place restore": {"restore", `{"mode":"in_place","confirmReplace":true,"targetTime":"2026-10-11T09:00:00Z"}`, service.ErrNoRoomForRestoreBackup},
		"a copy of now":       {"copy", `{"name":"staging"}`, service.ErrNoRoomForRestoreBackup},
	}
	refusals := map[error]int{service.ErrNoRoomForBackup: http.StatusConflict, service.ErrBackupRoomUnknown: http.StatusServiceUnavailable}
	for name, route := range routes {
		for refusal, status := range refusals {
			router, _ := roomRouter(t, refusal)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest("POST", "/api/provision/my1/backup/"+route.path, strings.NewReader(route.body)))
			want := route.want
			if refusal == service.ErrBackupRoomUnknown {
				want = refusal
			}
			if w.Code != status || !strings.Contains(w.Body.String(), want.Error()) {
				t.Errorf("%s: %d %s, want %d %q", name, w.Code, w.Body.String(), status, want)
			}
		}
		// Control: the same request with room goes through.
		router, _ := roomRouter(t, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/api/provision/my1/backup/"+route.path, strings.NewReader(route.body)))
		if w.Code >= 300 {
			t.Errorf("%s with room: %d %s", name, w.Code, w.Body.String())
		}
	}
}
