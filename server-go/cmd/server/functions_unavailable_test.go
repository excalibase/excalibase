package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func functionsRouter(t *testing.T, cfg config.AppConfig) http.Handler {
	t.Helper()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	return buildRouter(cfg, platform, instances, matrixDeps(t, instances))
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
