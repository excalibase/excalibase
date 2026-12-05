package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func functionsRouter(t *testing.T, cfg config.AppConfig) http.Handler {
	t.Helper()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := matrixDeps(t, instances)
	deps.fnHandler = handler.NewFunctionHandler(nil, nil, nil, nil, nil, "")
	return buildRouter(cfg, platform, instances, deps)
}

// EXC-965: a single host with no function runtime says so, with the same words on every route.
func TestFunctionsRoutes_SingleHostWithoutARuntimeAnswers503(t *testing.T) {
	router := functionsRouter(t, config.AppConfig{DeploymentMode: "selfhosted", ProvisionerMode: "docker"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/functions/v1/"+matrixProjectA+"/hello", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("public invoke: got %d, want 503", w.Code)
	}
	if !strings.Contains(w.Body.String(), "functions are not available on this install") {
		t.Fatalf("body = %s", w.Body.String())
	}
}

func TestFunctionsRoutes_SingleHostWithARuntimeIsNotRefused(t *testing.T) {
	router := functionsRouter(t, config.AppConfig{DeploymentMode: "selfhosted", ProvisionerMode: "docker", DenoRuntimeURLEnv: "http://deno-runtime:8000"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/functions/v1/"+matrixProjectA+"/hello", nil))
	if w.Code == http.StatusServiceUnavailable && strings.Contains(w.Body.String(), "not available on this install") {
		t.Fatalf("refused although a runtime is named: %s", w.Body.String())
	}
}

// The project-scoped gate comes after sign-in and project access: a caller who is not allowed in
// is told so first, and only a member learns that this install runs no function runtime.
func TestFunctionsProjectRoutes_RefuseOnlyAfterAuthAndAccess(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "selfhosted", ProvisionerMode: "docker"}
	router, who, _ := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
		deps.fnHandler = handler.NewFunctionHandler(nil, nil, nil, nil, nil, "")
	})
	path := "/api/projects/" + matrixProjectA + "/functions/"
	member := send(router, http.MethodGet, path, who[callerDeveloper], "")
	if member.Code != http.StatusServiceUnavailable || !strings.Contains(member.Body.String(), "functions_unavailable") {
		t.Fatalf("a member: %d %s, want 503 functions_unavailable", member.Code, member.Body.String())
	}
	if got := send(router, http.MethodGet, path, who[callerAnonymous], ""); got.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d, want 401 before the install's shape is told", got.Code)
	}
	if got := send(router, http.MethodGet, path, who[callerOtherOrg], ""); got.Code == http.StatusServiceUnavailable {
		t.Errorf("a caller outside the project learned the install has no runtime: %d", got.Code)
	}
}

const (
	gatedGrantedOrigin = "https://app.example.test"
	gatedOtherOrigin   = "https://other.example.test"
)

type grantingCorsStore struct{ origins []string }

func (s grantingCorsStore) GetCorsOrigins(context.Context, string) ([]string, error) {
	return s.origins, nil
}

func (s grantingCorsStore) SetCorsOrigins(context.Context, string, []string) error { return nil }

// Both public function routes go through the gate main.go wires: a route registered without it
// would answer the handler's own status and no CORS grant, so a browser could not read the refusal.
func TestFunctionsRoutes_PublicRoutesAreBehindTheCORSGate(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := matrixDeps(t, instances)
	deps.fnHandler = handler.NewFunctionHandler(nil, nil, nil, nil, nil, "")
	deps.fnHandler.SetCorsStore(grantingCorsStore{origins: []string{gatedGrantedOrigin}})
	router := buildRouter(config.AppConfig{DeploymentMode: "selfhosted", ProvisionerMode: "docker"}, platform, instances, deps)

	for _, path := range []string{"/functions/v1/" + matrixProjectA + "/hello", "/functions/v1/" + matrixProjectA + "/http/hello"} {
		granted := gatedCall(router, path, gatedGrantedOrigin)
		if granted.Code != http.StatusServiceUnavailable || granted.Header().Get("Access-Control-Allow-Origin") != gatedGrantedOrigin {
			t.Errorf("%s listed origin: %d, allow-origin %q; want 503 carrying the grant", path, granted.Code, granted.Header().Get("Access-Control-Allow-Origin"))
		}
		other := gatedCall(router, path, gatedOtherOrigin)
		if other.Code != http.StatusServiceUnavailable || other.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s unlisted origin: %d, allow-origin %q; want 503 with no grant", path, other.Code, other.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

// A browser asks first. The preflight of a public function route is the project's CORS answer too,
// on an install with no runtime as on any other: the listed origin may call, an unlisted one may not.
func TestFunctionsRoutes_PublicPreflightIsAnsweredByTheProjectsAllowlist(t *testing.T) {
	for name, cfg := range map[string]config.AppConfig{
		"no runtime":   {DeploymentMode: "selfhosted", ProvisionerMode: "docker"},
		"with runtime": {DeploymentMode: "selfhosted", ProvisionerMode: "docker", DenoRuntimeURLEnv: "http://deno-runtime:8000"},
	} {
		t.Run(name, func(t *testing.T) { checkPublicPreflight(t, cfg) })
	}
}

func checkPublicPreflight(t *testing.T, cfg config.AppConfig) {
	t.Helper()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := matrixDeps(t, instances)
	deps.fnHandler = handler.NewFunctionHandler(nil, nil, nil, nil, nil, "")
	deps.fnHandler.SetCorsStore(grantingCorsStore{origins: []string{gatedGrantedOrigin}})
	router := buildRouter(cfg, platform, instances, deps)

	for _, path := range []string{"/functions/v1/" + matrixProjectA + "/hello", "/functions/v1/" + matrixProjectA + "/http/hello"} {
		granted := gatedCallWith(router, http.MethodOptions, path, gatedGrantedOrigin)
		if granted.Code != http.StatusNoContent || granted.Header().Get("Access-Control-Allow-Origin") != gatedGrantedOrigin {
			t.Errorf("%s preflight, listed origin: %d, allow-origin %q; want 204 carrying the grant", path, granted.Code, granted.Header().Get("Access-Control-Allow-Origin"))
		}
		other := gatedCallWith(router, http.MethodOptions, path, gatedOtherOrigin)
		if other.Code != http.StatusForbidden || other.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%s preflight, unlisted origin: %d, allow-origin %q; want 403 with no grant", path, other.Code, other.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

func gatedCall(router http.Handler, path, origin string) *httptest.ResponseRecorder {
	return gatedCallWith(router, http.MethodPost, path, origin)
}

func gatedCallWith(router http.Handler, method, path, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}
