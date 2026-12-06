package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	readScope  = "read"
	writeScope = "write"
	appsBase   = "/api/projects/proj-a/apps"
)

func scopedGet(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, path, scopes string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if scopes != "" {
		request.Header.Set(testScopesHeader, scopes)
	}
	recorder := serve(request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

// A token that cannot write may not be handed what a plain variable holds, whatever role its owner has: the
// Owner's read-scoped token is as blind as a Viewer on both app reads.
func TestAppReadsHideVariableValuesFromAReadScopedToken(t *testing.T) {
	r, store, _ := setupAppRouterAsRole(t, newFakeSources("storefront_db"), features.NewStatic(features.All()...), domain.OrgRoleOwner)
	value := plainAPIKey
	store.apps[appKey("proj-a", "app-1")] = apphost.App{ID: "app-1", ProjectID: "proj-a", Name: "web", Image: "nginx:1", Port: 8080, Replicas: 1, Version: 1,
		Env: []apphost.EnvVar{{Name: "STRIPE_KEY", Kind: apphost.KindLiteral, Value: &value}}}
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		r.ServeHTTP(recorder, request)
		return recorder
	}
	for _, path := range []string{appsBase + "/", appsBase + "/app-1/"} {
		if body := scopedGet(t, serve, path, readScope); strings.Contains(body, plainAPIKey) || !strings.Contains(body, "STRIPE_KEY") {
			t.Errorf("%s with a read token: %s", path, body)
		}
		for _, scopes := range []string{"", writeScope} {
			if body := scopedGet(t, serve, path, scopes); !strings.Contains(body, plainAPIKey) {
				t.Errorf("%s with scopes %q lost the value: %s", path, scopes, body)
			}
		}
	}
}

// The same rule on the deploy reads, which carry what the app printed.
func TestDeployReadsHideLogsFromAReadScopedToken(t *testing.T) {
	deployer := newFakeAppDeployer()
	deployer.listDeploys = []*apphost.Deploy{deployWithLogs()}
	deployer.getDeploy[deployHandlerProject+"/app-1/dep-1"] = deployWithLogs()
	router := routerAsRole(t, deployer, domain.OrgRoleOwner)
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	for _, path := range []string{"/deploys", "/deploys/dep-1"} {
		full := "/api/projects/" + deployHandlerProject + "/apps/app-1" + path
		if body := scopedGet(t, serve, full, readScope); strings.Contains(body, "connection refused") || strings.Contains(body, "migration 7 failed") {
			t.Errorf("%s with a read token: %s", path, body)
		}
		for _, scopes := range []string{"", writeScope} {
			if body := scopedGet(t, serve, full, scopes); !strings.Contains(body, "connection refused") {
				t.Errorf("%s with scopes %q lost the logs: %s", path, scopes, body)
			}
		}
	}
}
