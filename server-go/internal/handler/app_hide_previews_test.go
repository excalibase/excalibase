package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

type lookupFake struct {
	apps map[string]*apphost.App
	err  error
}

func (l lookupFake) Get(projectID, id string) (*apphost.App, error) {
	return l.apps[projectID+"/"+id], l.err
}

func hidingRouter(lookup AppLookup) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps/{appId}", func(r chi.Router) {
		r.Use(HidePreviewApps(lookup))
		r.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
		r.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	})
	return r
}

// A preview app is the platform's, not the project's: no verb on it works from a person's request, whatever the path.
func TestHidePreviewApps_AnswersNotFoundForAPreviewAppOnEveryVerb(t *testing.T) {
	lookup := lookupFake{apps: map[string]*apphost.App{
		"p1/pv-1":  {ID: "pv-1", ProjectID: "p1", PreviewOf: "app-1"},
		"p1/app-1": {ID: "app-1", ProjectID: "p1"},
		"p2/pv-1":  {ID: "pv-1", ProjectID: "p2"},
	}}
	router := hidingRouter(lookup)
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodPut, http.MethodPost, http.MethodDelete} {
		for _, suffix := range []string{"", "/", "/deploy", "/secrets/KEY", "/disk", "/logs", "/domains/"} {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(method, "/api/projects/p1/apps/pv-1"+suffix, nil))
			if recorder.Code != http.StatusNotFound {
				t.Errorf("%s %s: status %d, want 404", method, suffix, recorder.Code)
			}
		}
	}
	for _, path := range []string{"/api/projects/p1/apps/app-1/deploy", "/api/projects/p2/apps/pv-1", "/api/projects/p1/apps/nope", "/api/projects/p1/apps/bad%20id"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusTeapot {
			t.Errorf("%s: status %d, want the handler's own answer", path, recorder.Code)
		}
	}
}

// A store that cannot answer must not let a request through to a preview app.
func TestHidePreviewApps_FailsClosedWhenTheStoreCannotAnswer(t *testing.T) {
	recorder := httptest.NewRecorder()
	hidingRouter(lookupFake{err: errors.New("db down")}).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/projects/p1/apps/pv-1", nil))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", recorder.Code)
	}
}
