package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An install with no way into the database answers every performance route as not available, never a panic:
// a single host once reached a nil cluster client from all three.
func TestPerformanceRoutesWithoutADatabaseRuntimeAnswerNotImplemented(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "p1", Namespace: "ns", Status: "ACTIVE", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, DatabaseName: "app"}); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Route("/{projectId}/performance", NewPerformanceHandler(service.NewPerformanceService(store, nil)).Routes)
	for _, route := range []string{"summary", "top-queries", "wait-events"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/p1/performance/"+route, nil))
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s: status %d: %s", route, rec.Code, rec.Body.String())
		}
	}
	// The control: a project the store does not know is still the server error it was, so 501 is the runtime's alone.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope/performance/summary", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("an unknown project: status %d", rec.Code)
	}
}
