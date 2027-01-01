package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
)

const writeCapableMessage = "this route requires a write-capable credential"

// A build log can print what the build was given, so a token that cannot write is refused it whatever role its
// owner holds: the refusal comes before the service is asked anything.
func TestBuildLogsRefuseAReadScopedToken(t *testing.T) {
	service := sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn})
	routes := map[string]http.Handler{
		"/api/projects/p1/apps/a1/builds/b1":  callerWithProjectRole(domain.OrgRoleOwner)(appGitRouter(service, true)),
		"/api/projects/p1/sites/s1/builds/b1": callerWithProjectRole(domain.OrgRoleOwner)(gitRouter(service)),
	}
	for path, router := range routes {
		request := gitRequest(http.MethodGet, path, "")
		request.Header.Set(testScopesHeader, readScope)
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), writeCapableMessage) {
			t.Errorf("%s with a read token = %d %s", path, recorder.Code, recorder.Body.String())
		}
	}
}

// Build argument values are shown only to a Developer or above on a token that can write.
func TestBuildArgValuesAreHiddenFromAReadScopedToken(t *testing.T) {
	cases := []struct {
		role, scopes string
		want         bool
	}{
		{domain.OrgRoleOwner, readScope, false},
		{domain.OrgRoleViewer, "", false},
		{domain.OrgRoleDeveloper, "", true},
		{domain.OrgRoleDeveloper, writeScope, true},
	}
	for _, tc := range cases {
		var got bool
		probe := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = seesBuildArgValues(r) })
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.scopes != "" {
			request.Header.Set(testScopesHeader, tc.scopes)
		}
		callerWithProjectRole(tc.role)(probe).ServeHTTP(httptest.NewRecorder(), request)
		if got != tc.want {
			t.Errorf("role %s scopes %q: sees values %v, want %v", tc.role, tc.scopes, got, tc.want)
		}
	}
}

// logRoute is one log route wired to real, fake-backed services so that, guard or no guard, it answers cleanly.
type logRoute struct {
	name   string
	path   string
	router http.Handler
	// user is the signed-in user for a platform route; the project routes take their caller from the role header.
	user *domain.User
}

func auditLogRoute(t *testing.T) logRoute {
	t.Helper()
	store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"p1": {ProjectID: "p1", OrgID: "org-1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-p1"},
	}}
	client := k8s.NewMockClient()
	client.PodLogs = map[string]string{"ctr-p1/ctr-p1": `{"logger":"pgaudit","message":"AUDIT: SESSION,1,1,WRITE,INSERT,,,\"insert into t values ('s3cret')\""}`}
	audit := NewAuditHandler(service.NewAuditService(store, client, newDockerProvSvc(t, store)))
	router := chi.NewRouter()
	router.Use(callerWithProjectRole(domain.OrgRoleOwner))
	router.Route("/api/provision/{projectId}/audit", func(r chi.Router) {
		audit.Routes(r, func(next http.Handler) http.Handler { return next })
	})
	return logRoute{name: "audit", path: "/api/provision/p1/audit/logs", router: router}
}

func adminLogRoute(t *testing.T) logRoute {
	t.Helper()
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"success"}`)) }))
	t.Cleanup(loki.Close)
	router := chi.NewRouter()
	router.Route("/api/admin", NewAdminHandler(nil, nil, nil, nil, nil, loki.URL, nil).Routes)
	return logRoute{name: "admin", path: "/api/admin/logs", router: router, user: &domain.User{ID: "boss", Role: "platform_admin", Active: true}}
}

func (route logRoute) get(scopes string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, route.path, nil)
	request.Header.Set(testScopesHeader, scopes)
	if route.user != nil {
		request = request.WithContext(auth.SetUser(auth.SetToken(request.Context(), &domain.AccessToken{Scopes: scopes}), route.user))
	}
	recorder := httptest.NewRecorder()
	route.router.ServeHTTP(recorder, request)
	return recorder
}

// The database audit log carries statement text with its literal values, and the platform log search carries every
// tenant's output: a token that cannot write is refused both whatever its owner's role, and a session or a write
// token still reads them.
func TestAuditAndAdminLogsNeedAWriteCapableCredential(t *testing.T) {
	for _, route := range []logRoute{auditLogRoute(t), adminLogRoute(t)} {
		refused := route.get(readScope)
		if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), writeCapableMessage) {
			t.Errorf("%s with a read token = %d %s", route.name, refused.Code, refused.Body.String())
		}
		for _, scopes := range []string{"session", writeScope} {
			if allowed := route.get(scopes); allowed.Code != http.StatusOK {
				t.Errorf("%s with scopes %q = %d %s", route.name, scopes, allowed.Code, allowed.Body.String())
			}
		}
	}
}

// The log store's own failure is answered in our words: its 502 would reach the administrator as another page.
func TestALogStoreThatFailsIsToldInOurWords(t *testing.T) {
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	t.Cleanup(loki.Close)
	router := chi.NewRouter()
	router.Route("/api/admin", NewAdminHandler(nil, nil, nil, nil, nil, loki.URL, nil).Routes)
	route := logRoute{path: "/api/admin/logs", router: router, user: &domain.User{ID: "boss", Role: "platform_admin", Active: true}}
	if rec := route.get(""); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "502") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
