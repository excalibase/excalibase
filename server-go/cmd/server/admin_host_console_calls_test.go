package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

type noNetRawContainers struct{}

func (noNetRawContainers) ContainersWithNetRaw(context.Context) ([]provisioner.NetRawContainer, error) {
	return nil, nil
}

func (noNetRawContainers) RecreateWithoutNetRaw(context.Context, string) error { return nil }

func getOnAdminHost(router http.Handler, path, session string) int {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = testAdminHost
	req.Header.Set("Authorization", "Bearer "+session)
	req.Header.Set(adminaccess.AssertionHeader, validAssertion)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// Every read the admin console makes is routed and admitted on the admin host; none of them is a 404 or 403.
func TestAdminHost_AnswersEveryCallTheConsoleMakes(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "cloud", AdminHost: testAdminHost}
	router, _, admins := buildMatrixWith(t, cfg, func(deps *handlerDeps) {
		deps.adminAssertions = assertionChecker{}
		deps.tenantsAdminHandler = handler.NewAdminTenantContainersHandler(noNetRawContainers{})
	})
	session := admins[callerAdminSession]
	for _, path := range []string{
		"/api/config", "/api/auth/me", "/api/admin/console/overview", "/api/admin/storage",
		"/api/admin/tiers", "/api/admin/tenant-containers/net-raw",
	} {
		t.Run(path, func(t *testing.T) {
			// The matrix fakes hold no tier or storage data, so a read may fail; it must still be routed and admitted.
			if got := getOnAdminHost(router, path, session); got == http.StatusNotFound || got == http.StatusForbidden {
				t.Fatalf("GET %s on the admin host: got %d, want it routed and admitted", path, got)
			}
		})
	}
}

// The customer's own routes stay refused on the admin host.
func TestAdminHost_StillRefusesCustomerRoutes(t *testing.T) {
	cfg := config.AppConfig{DeploymentMode: "cloud", AdminHost: testAdminHost}
	router, _, admins := buildMatrixWith(t, cfg, func(deps *handlerDeps) { deps.adminAssertions = assertionChecker{} })
	session := admins[callerAdminSession]
	for _, path := range []string{"/api/orgs", "/api/provision", "/api/notices/active", "/api/tiers"} {
		t.Run(path, func(t *testing.T) {
			if got := getOnAdminHost(router, path, session); got != http.StatusNotFound {
				t.Fatalf("GET %s on the admin host: got %d, want 404", path, got)
			}
		})
	}
}
