package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A paused project has no database pod: the performance routes answer it like the other
// database routes (409 "project is not running"), never a 500 with the pod's name in the log (EXC-1055).
func TestPerformanceRoutesAnswerAPausedProjectAsNotRunning(t *testing.T) {
	for _, status := range []string{"PAUSED", "PAUSING", "RESUMING"} {
		store, _ := storage.NewFileSystemStore(t.TempDir())
		if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", Namespace: "ns", Status: status, DBType: domain.PostgreSQL, DatabaseName: "app"}); err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		router.Route("/{projectId}/performance", NewPerformanceHandler(service.NewPerformanceService(store, k8s.NewMockClient())).Routes)
		for _, route := range []string{"summary", "top-queries", "wait-events"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p1/performance/"+route, nil))
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "project is not running") {
				t.Errorf("%s %s: status %d: %s", status, route, rec.Code, rec.Body.String())
			}
		}
	}
}
