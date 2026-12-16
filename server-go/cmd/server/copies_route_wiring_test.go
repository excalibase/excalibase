package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// The copies route is mounted, and its read-only login sibling refuses a Developer.
func TestCopiesRoutes_AreMountedOnTheRealRouter(t *testing.T) {
	router, who, _ := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(*handlerDeps) {})
	if matrixRequest(router, http.MethodPut, "/api/provision/proj-a/copies", who[callerDeveloper]) == http.StatusNotFound {
		t.Error("PUT copies is not mounted")
	}
	if got := matrixRequest(router, http.MethodPost, "/api/provision/proj-a/read-login", who[callerDeveloper]); got != http.StatusForbidden {
		t.Errorf("POST read-login as a developer: status %d, want 403", got)
	}
}
