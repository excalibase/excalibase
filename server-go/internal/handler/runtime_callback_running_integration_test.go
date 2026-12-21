//go:build integration

package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	pgtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/go-chi/chi/v5"
)

// The runtime callbacks read the platform database through the real guard:
// suspending the owner stops a warm runtime's storage callbacks at once, an
// unsuspend brings them back, and so does a project row going to DELETING.
func TestRuntimeStorageCallbacksFollowTheProjectsStandingInPostgres(t *testing.T) {
	store := pgtest.New(t)
	seedProjectOfOwner(t, store)

	h := NewStorageHandler(newStubbedStorageService(t, newInMemoryBucketStoreForTest(), newStorageBackendStub(), nil), store)
	h.SetRuntimeSecret(cbSecret)
	h.SetOrgGuard(suspensionGuard(store))
	r := chi.NewRouter()
	h.InternalRoutes(r)

	mint := func() int {
		req := httptest.NewRequest(http.MethodPost, "/internal/storage/"+suspendedProjectID+"/upload-url",
			strings.NewReader(`{"contentType":"image/png","size":16}`))
		req.Header.Set(runtimeTokenHeader, edgefn.DeriveRuntimeSecret(cbSecret, suspendedProjectID))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	if code := mint(); code != http.StatusOK {
		t.Fatalf("precondition: upload link for a running project = %d, want 200", code)
	}
	suspendOwner(t, store)
	if code := mint(); code != http.StatusForbidden {
		t.Fatalf("upload link after the owner was suspended = %d, want 403", code)
	}
	unsuspendOwner(t, store)
	if code := mint(); code != http.StatusOK {
		t.Fatalf("upload link after the unsuspend = %d, want 200: the runtime must come back", code)
	}
	if _, err := store.DB().Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, suspendedProjectID); err != nil {
		t.Fatalf("mark deleting: %v", err)
	}
	if code := mint(); code != http.StatusConflict {
		t.Fatalf("upload link for a project being deleted = %d, want 409", code)
	}
}
