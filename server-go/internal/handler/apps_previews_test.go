package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

func appPreviewRouter(service *sitebuilds.Service, flagOn bool, audit auditWriter) http.Handler {
	h := NewAppGitHandler(service)
	h.SetAuditLog(audit)
	gate := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Rung") != name && r.Header.Get("X-Rung") != "admin" {
					http.Error(w, "gate "+name, http.StatusForbidden)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
	}
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps/{appId}", func(r chi.Router) {
		h.PreviewRoutes(r, gate("developer"), gate("admin"), darkGate(flagOn))
	})
	return r
}

func appPreviewRequest(method, path, rung, body string) *http.Request {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("X-Rung", rung)
	return request
}

var appPreviewRoutes = []struct{ method, path string }{
	{"GET", "/api/projects/p1/apps/a1/previews"}, {"PUT", "/api/projects/p1/apps/a1/previews/mode"},
	{"PUT", "/api/projects/p1/apps/a1/previews/access"},
}

// With the apppreviews flag off every preview route answers as if it were never mounted.
func TestAppPreviews_FlagOffIsNotFound(t *testing.T) {
	router := appPreviewRouter(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}), false, nil)
	for _, route := range appPreviewRoutes {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, appPreviewRequest(route.method, route.path, "admin", "{}"))
		if recorder.Code != http.StatusNotFound || recorder.Body.String() != "404 page not found\n" {
			t.Errorf("%s %s = %d %q, want unmounted", route.method, route.path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestAppPreviews_ModeNeedsDeveloperAndAccessNeedsAdmin(t *testing.T) {
	router := appPreviewRouter(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}), true, nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", "developer", "{}"))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "gate admin") {
		t.Fatalf("developer on access = %d %s", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/mode", "viewer", "{}"))
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "gate developer") {
		t.Fatalf("viewer on mode = %d %s", recorder.Code, recorder.Body.String())
	}
}

// Git builds of apps not wired here say why, as the git routes do.
func TestAppPreviews_SayWhyWithoutAppBuilds(t *testing.T) {
	router := appPreviewRouter(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}), true, nil)
	for _, route := range appPreviewRoutes {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, appPreviewRequest(route.method, route.path, "admin", `{"mode":"off"}`))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", route.method, route.path, recorder.Code)
		}
	}
}

func TestAppPreviews_PreviewsOffAnswersNotFound(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeAppGitError(recorder, sitebuilds.ErrAppPreviewsOff)
	if recorder.Code != http.StatusNotFound {
		t.Errorf("= %d, want 404", recorder.Code)
	}
}

// The opt-ins widen what a preview reaches, so each change is recorded.
func TestAppPreviews_AccessIsAudited(t *testing.T) {
	audit := &recordedAudit{}
	h := NewAppGitHandler(nil)
	h.SetAuditLog(audit)
	request := httptest.NewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", nil)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("projectId", "p1")
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	h.auditPreviewAccess(request, "a1", sitebuilds.PreviewAccess{PublicLinks: true})
	if len(audit.entries) != 1 || audit.entries[0].Action != "app_preview.access.update" || audit.entries[0].ResourceID != "a1" ||
		audit.entries[0].ProjectID != "p1" || !strings.Contains(audit.entries[0].Details, "publicLinks") {
		t.Errorf("audit = %+v", audit.entries)
	}
}

// previewStore is the one connection the settings routes read and write.
type previewStore struct {
	sitebuilds.Store
	connection *sitebuilds.AppConnection
}

func (s *previewStore) GetAppConnection(context.Context, string, string) (*sitebuilds.AppConnection, error) {
	return s.connection, nil
}

func (s *previewStore) SaveAppPreviewAccess(_ context.Context, _, _ string, access sitebuilds.PreviewAccess) error {
	s.connection.Previews.PreviewAccess = access
	return nil
}

type previewApps struct{}

func (previewApps) Get(projectID, id string) (*apphost.App, error) {
	return &apphost.App{ID: id, ProjectID: projectID, Name: id}, nil
}

// Changing the opt-ins through the route leaves an audit entry, and a refused change leaves none.
func TestAppPreviews_AccessRouteWritesTheAuditEntry(t *testing.T) {
	store := &previewStore{connection: &sitebuilds.AppConnection{}}
	service := sitebuilds.NewService(store, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	service.EnableApps(sitebuilds.AppSupport{Apps: previewApps{}, Flags: features.NewStatic(features.AppGitBuilds, features.AppPreviews)})
	audit := &recordedAudit{}
	router := appPreviewRouter(service, true, audit)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", "admin", `{"publicLinks":true}`))
	if recorder.Code != http.StatusOK || len(audit.entries) != 1 || audit.entries[0].Action != "app_preview.access.update" {
		t.Fatalf("status %d, audit %+v, body %s", recorder.Code, audit.entries, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, appPreviewRequest("PUT", "/api/projects/p1/apps/a1/previews/access", "admin", `{"forks":true}`))
	if recorder.Code == http.StatusOK || len(audit.entries) != 1 {
		t.Fatalf("a refused change: status %d, audit entries %d", recorder.Code, len(audit.entries))
	}
}
