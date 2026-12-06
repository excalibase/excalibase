package handler

import (
	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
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

// The database audit log carries statement text with its literal values, and the platform log search carries every
// tenant's output: both are refused to a token that cannot write, whatever its owner's role.
func TestAuditAndAdminLogsRefuseAReadScopedToken(t *testing.T) {
	audit := chi.NewRouter()
	audit.Use(callerWithProjectRole(domain.OrgRoleOwner))
	audit.Route("/api/provision/{projectId}/audit", func(r chi.Router) {
		NewAuditHandler(nil).Routes(r, func(next http.Handler) http.Handler { return next })
	})
	admin := chi.NewRouter()
	admin.Route("/api/admin", NewAdminHandler(nil, nil, nil, nil, nil, "http://loki.invalid", nil).Routes)
	for name, tc := range map[string]struct {
		router http.Handler
		path   string
		user   *domain.User
	}{
		"audit": {audit, "/api/provision/p1/audit/logs", nil},
		"admin": {admin, "/api/admin/logs", &domain.User{ID: "boss", Role: "platform_admin", Active: true}},
	} {
		request := httptest.NewRequest(http.MethodGet, tc.path, nil)
		request.Header.Set(testScopesHeader, readScope)
		if tc.user != nil {
			request = request.WithContext(auth.SetUser(auth.SetToken(request.Context(), &domain.AccessToken{Scopes: readScope}), tc.user))
		}
		recorder := httptest.NewRecorder()
		tc.router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), writeCapableMessage) {
			t.Errorf("%s with a read token = %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
}
