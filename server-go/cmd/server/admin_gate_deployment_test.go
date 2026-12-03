package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/config"
)

var triageRoutes = []struct{ method, path string }{
	{http.MethodGet, "/api/admin/triage/queue"},
	{http.MethodGet, "/api/admin/triage/reviews/7/context"},
	{http.MethodPost, "/api/admin/triage/reviews/7/report"},
	{http.MethodPost, "/api/admin/triage/runs"},
}

// gateAnswer builds the gate the real wiring builds for cfg and returns what a request to host gets.
func gateAnswer(cfg config.AppConfig, host, method, path string) int {
	gate := adminaccess.Gate(adminGate(cfg, &handlerDeps{}))
	reached := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	gate(reached).ServeHTTP(rec, req)
	return rec.Code
}

// A self-hosted install, single host included, sets no ADMIN_HOST: the gate stays out of the way and the triage
// agent reaches its routes with its service token on the Studio host.
func TestAdminGate_SelfHostedWithoutAdminHostReachesTheTriageRoutes(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	for _, route := range triageRoutes {
		if got := gateAnswer(cfg, "studio.example.test", route.method, route.path); got != http.StatusOK {
			t.Errorf("%s %s: got %d, want the request to pass the gate", route.method, route.path, got)
		}
	}
}

// A cloud install with no ADMIN_HOST serves no admin route on any host, the public app host included.
func TestAdminGate_CloudWithoutAdminHostHidesTheTriageRoutes(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "cloud"}
	for _, route := range triageRoutes {
		if got := gateAnswer(cfg, "app.example.test", route.method, route.path); got != http.StatusNotFound {
			t.Errorf("%s %s: got %d, want 404", route.method, route.path, got)
		}
	}
}

// A mode nothing recognises must never reach the gate: config refuses it at boot, because the gate would
// treat it as self-hosted and mount /api/admin on every host.
func TestAdminGate_AMisspelledModeStopsTheBootBeforeTheGateExists(t *testing.T) {
	for _, mode := range []string{"Cloud", "cloud ", "prod"} {
		if err := (config.AppConfig{AppTmpPercent: 25, DeploymentMode: mode}).Validate(); err == nil {
			t.Errorf("mode %q passed Validate", mode)
		}
	}
}
