package handler

import (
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
