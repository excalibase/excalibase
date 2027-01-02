package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// Staff delete a protected project, alone or with its organization, beside its open job: taking the protection off is a
// step of that delete. The customer's own switch waits for the job, and a job staff hold keeps the project and its protection.
func TestStaffDropAProtectedProjectBesideItsOpenJob(t *testing.T) {
	for name, path := range map[string]string{"the project": "/api/admin/projects/proj-x", "its organization": "/api/admin/orgs/org-1?cascade=true"} {
		yes, held := true, true
		store := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
			"proj-x": {ProjectID: "proj-x", OrgID: "org-1", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-x", DeletionProtection: &yes},
		}}
		svc := newDockerProvSvc(t, store)
		svc.SetOperationClaimer(&service.OpenJobClaimer{Inner: service.NewInProcessOperationClaimer(),
			Open:          func(context.Context, string) (bool, error) { return true, nil },
			RefusesDelete: func(context.Context, string) (bool, error) { return held, nil }})
		h := NewAdminHandler(svc, store, &adminOrgStore{org: &domain.Org{ID: "org-1", Slug: "acme"}}, &syncAudit{}, nil, "", nil)
		r := chi.NewRouter()
		r.Delete("/api/admin/projects/{projectId}", h.ForceDropProject)
		r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
		drop := func() *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("DELETE", path, strings.NewReader(revokeReasonBody)))
			return w
		}
		if err := svc.SetDeletionProtection("proj-x", false); err == nil {
			t.Errorf("%s: the customer switched the protection beside the job", name)
		}
		drop()
		if got, _ := store.FindByProjectID("proj-x"); got == nil || got.DeletionProtection == nil || !*got.DeletionProtection {
			t.Errorf("%s: a job staff hold: left %+v", name, got)
		}
		held = false
		w := drop()
		if got, _ := store.FindByProjectID("proj-x"); w.Code != http.StatusOK || got != nil {
			t.Errorf("%s: %d %s, left %+v", name, w.Code, w.Body, got)
		}
	}
}
