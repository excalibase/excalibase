package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type finderOf struct {
	items map[string]*domain.DatabaseInstance
	err   error
}

func (f finderOf) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	return f.items[id], f.err
}

func guardedRouter(f finderOf) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) {
		r.Use(RefuseWritesToReplica(f))
		ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
		r.Get("/", ok)
		r.Post("/", ok)
		r.Delete("/", ok)
	})
	return r
}

func TestNothingIsDeployedOntoAReadReplica(t *testing.T) {
	h := guardedRouter(finderOf{items: map[string]*domain.DatabaseInstance{
		"proj-replica": {ProjectID: "proj-replica", Kind: domain.KindReadReplica, SourceProjectID: "proj-src"},
		"proj-src":     {ProjectID: "proj-src"},
	}})
	for method, want := range map[string]int{http.MethodPost: http.StatusConflict, http.MethodDelete: http.StatusConflict, http.MethodGet: http.StatusNoContent} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "/api/projects/proj-replica/apps/", nil))
		if w.Code != want {
			t.Errorf("%s on a replica: %d, want %d", method, w.Code, want)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/projects/proj-src/apps/", nil))
	if w.Code != http.StatusNoContent {
		t.Errorf("a primary takes apps: %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/projects/proj-nobody/apps/", nil))
	if w.Code != http.StatusNoContent {
		t.Errorf("an unknown project is left to the routes' own answer: %d", w.Code)
	}
}

func TestAProjectThatCannotBeReadIsRefusedNotLetThrough(t *testing.T) {
	h := guardedRouter(finderOf{err: errors.New("pq: down at 10.0.0.1")})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/projects/proj-x/apps/", nil))
	if w.Code != http.StatusInternalServerError || w.Body.Len() == 0 || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}
