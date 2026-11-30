package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func metricsTestRouter(t *testing.T) http.Handler {
	t.Helper()
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	return buildRouter(cfg, platform, instances, matrixDeps(t, instances))
}

func metricsStatus(handler http.Handler, method string) int {
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(method, "/metrics", nil))
	return w.Code
}

func TestMetricsIsNotReachableOnPublicListener(t *testing.T) {
	router := metricsTestRouter(t)
	if got := metricsStatus(router, http.MethodGet); got != http.StatusNotFound {
		t.Fatalf("public listener GET /metrics: got %d, want 404", got)
	}
}

func TestMetricsIsServedOnInternalListenerForGetAndHeadOnly(t *testing.T) {
	internal := custommw.MarkInternalListener(metricsTestRouter(t))
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		if got := metricsStatus(internal, method); got != http.StatusOK {
			t.Errorf("internal %s /metrics: got %d, want 200", method, got)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodDelete, "ZZQ1"} {
		if got := metricsStatus(internal, method); got != http.StatusMethodNotAllowed {
			t.Errorf("internal %s /metrics: got %d, want 405", method, got)
		}
	}
}
