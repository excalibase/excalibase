package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// sourceFirstStore lists the source before its replica, the order that trips a cascade that walks the list as given.
type sourceFirstStore struct{ *inMemoryInstanceStore }

func (s sourceFirstStore) FindAll() ([]*domain.DatabaseInstance, error) {
	return []*domain.DatabaseInstance{s.insts["proj-src"], s.insts["proj-replica"]}, nil
}

// EXC-956: revoking an org tears the replica down before its source, so the source's delete guard does not
// leave the cascade half done.
func TestAdmin_RevokeOrg_TearsReplicasDownBeforeTheirSources(t *testing.T) {
	inner := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj-src":     {ProjectID: "proj-src", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-src"},
		"proj-replica": {ProjectID: "proj-replica", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-rep", Kind: domain.KindReadReplica, SourceProjectID: "proj-src"},
	}}
	store := sourceFirstStore{inner}
	orgStore := &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme"}}
	h := NewAdminHandler(newDockerProvSvc(t, inner), store, orgStore, &captureAudit{}, nil, "", nil)

	r := chi.NewRouter()
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	req := httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s, want the whole cascade done", w.Code, w.Body)
	}
	if len(inner.insts) != 0 {
		t.Fatalf("left behind: %v", inner.insts)
	}
	if !orgStore.deleted {
		t.Error("the org stays only while a project of it could not be torn down")
	}
}
