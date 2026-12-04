package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// namelessListingStore is a store whose reads skip a database without stored
// infra names, but which can still say that one exists.
type namelessListingStore struct {
	*inMemoryInstanceStore
	nameless map[string][]string
}

func (s *namelessListingStore) NamelessProjectIDs(orgID string) ([]string, error) {
	return s.nameless[orgID], nil
}

// A database the store skips for want of names is still in the org: revoking
// the org must report it as not torn down, send no closure notice and keep the org.
func TestAdmin_RevokeOrg_ANamelessProjectIsNotSilentlySkipped(t *testing.T) {
	store := &namelessListingStore{
		inMemoryInstanceStore: &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
			"proj-1": {ProjectID: "proj-1", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-1"},
		}},
		nameless: map[string][]string{"org-9": {"proj-nameless"}},
	}
	provSvc := newDockerProvSvc(t, store.inMemoryInstanceStore)
	orgStore := &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme"}}
	h := NewAdminHandler(provSvc, store, orgStore, &captureAudit{}, nil, "", nil)

	r := chi.NewRouter()
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	req := httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if orgStore.deleted {
		t.Error("the org row must stay while a database of it could not be torn down")
	}
	if !strings.Contains(w.Body.String(), "proj-nameless") {
		t.Errorf("response %d %s must name the database left behind", w.Code, w.Body.String())
	}
	if w.Code == http.StatusOK {
		t.Errorf("status %d: a partial cascade must not answer OK", w.Code)
	}
}
