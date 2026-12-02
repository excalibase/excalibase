package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// The matrix router must serve the permission routes for real; a nil handler
// there only showed up as a panic that the router's recoverer turned into a 500.
func TestMatrixDepsServePermissionDocumentWithoutPanic(t *testing.T) {
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"})
	deps := matrixDeps(t, instances)
	if deps.permissionHandler == nil {
		t.Fatal("matrixDeps leaves permissionHandler nil")
	}
	router := chi.NewRouter()
	router.Route("/api/provision/{projectId}/permissions", deps.permissionHandler.PermissionRoutes)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/provision/"+matrixProjectA+"/permissions/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body)
	}
}
