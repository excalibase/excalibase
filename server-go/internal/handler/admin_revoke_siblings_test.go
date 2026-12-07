package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// firstDatabaseFirstStore lists the project's own database before the one added to it, the order that trips a
// cascade that walks the list as given.
type firstDatabaseFirstStore struct{ *inMemoryInstanceStore }

func (s firstDatabaseFirstStore) FindAll() ([]*domain.DatabaseInstance, error) {
	return []*domain.DatabaseInstance{s.insts["proj-first"], s.insts["proj-added"]}, nil
}

// EXC-946: revoking an org tears a database added to a project down before the project's own database, whose
// delete guard would otherwise leave the cascade half done.
func TestAdmin_RevokeOrg_TearsAddedDatabasesDownBeforeTheProjectsOwn(t *testing.T) {
	made := func(minute int) *domain.FlexTime {
		return &domain.FlexTime{Time: time.Date(2026, 12, 7, 10, minute, 0, 0, time.UTC)}
	}
	first := &domain.DatabaseInstance{ProjectID: "proj-first", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-first", CreatedAt: made(1)}
	added := &domain.DatabaseInstance{ProjectID: "proj-added", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-added", CreatedAt: made(2)}
	inner := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{first.ProjectID: first, added.ProjectID: added}}
	containers := fakestore.NewProjects()
	project := &domain.Project{OrgID: "org-9", Name: "shop", Namespace: first.Namespace, Status: domain.ProjectActive}
	err := containers.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), project); err != nil {
			return err
		}
		if err := w.InsertDatabase(context.Background(), first, project.ID); err != nil {
			return err
		}
		return w.InsertDatabase(context.Background(), added, project.ID)
	})
	if err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	provSvc := newDockerProvSvc(t, inner)
	provSvc.SetContainerStore(containers)
	orgStore := &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme"}}
	h := NewAdminHandler(provSvc, firstDatabaseFirstStore{inner}, orgStore, &captureAudit{}, nil, "", nil)

	r := chi.NewRouter()
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody)))

	if w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s, want the whole cascade done in one run", w.Code, w.Body)
	}
	if len(inner.insts) != 0 || !orgStore.deleted {
		t.Fatalf("left behind: %v (org deleted: %v)", inner.insts, orgStore.deleted)
	}
}
