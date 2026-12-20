package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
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
	containers := fakestore.NewProjects()
	inner := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{first.ProjectID: first, added.ProjectID: added}, hooks: &deleteHooks{deletes: map[string]int{}, onDelete: containers.ForgetDatabase}}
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

// containerReads records which databases' containers are read.
type containerReads struct {
	storage.ProjectWriteStore
	read []string
}

func (c *containerReads) ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error) {
	c.read = append(c.read, databaseID)
	return c.ProjectWriteStore.ProjectForDatabase(ctx, databaseID)
}

// Revoking one org orders only that org's databases: no other org's container is read.
func TestAdmin_RevokeOrg_ReadsOnlyTheRevokedOrgsContainers(t *testing.T) {
	own := &domain.DatabaseInstance{ProjectID: "proj-own", OrgID: "org-9", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-own"}
	other := &domain.DatabaseInstance{ProjectID: "proj-other", OrgID: "org-7", DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Namespace: "ctr-other"}
	projects := fakestore.NewProjects()
	inner := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{own.ProjectID: own, other.ProjectID: other}, hooks: &deleteHooks{deletes: map[string]int{}, onDelete: projects.ForgetDatabase}}
	for _, inst := range []*domain.DatabaseInstance{own, other} {
		seedContainer(t, projects, inst)
	}
	containers := &containerReads{ProjectWriteStore: projects}
	provSvc := newDockerProvSvc(t, inner)
	provSvc.SetContainerStore(containers)
	orgStore := &adminOrgStore{org: &domain.Org{ID: "org-9", Slug: "acme"}}
	h := NewAdminHandler(provSvc, inner, orgStore, &captureAudit{}, nil, "", nil)

	r := chi.NewRouter()
	r.Delete("/api/admin/orgs/{orgId}", h.RevokeOrg)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/admin/orgs/org-9?cascade=true", strings.NewReader(revokeReasonBody)))

	if w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if slices.Contains(containers.read, other.ProjectID) {
		t.Fatalf("containers read %v, want none of another org's", containers.read)
	}
	if !slices.Contains(containers.read, own.ProjectID) {
		t.Fatalf("containers read %v, want the revoked org's database ordered", containers.read)
	}
	if _, kept := inner.insts[other.ProjectID]; !kept || len(inner.insts) != 1 {
		t.Fatalf("left %v, want only the other org's database", inner.insts)
	}
}

func seedContainer(t *testing.T, projects *fakestore.Projects, inst *domain.DatabaseInstance) {
	t.Helper()
	project := &domain.Project{OrgID: inst.OrgID, Name: inst.ProjectID, Namespace: inst.Namespace, Status: domain.ProjectActive}
	err := projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		if err := w.CreateProject(context.Background(), project); err != nil {
			return err
		}
		return w.InsertDatabase(context.Background(), inst, project.ID)
	})
	if err != nil {
		t.Fatalf("seed the container of %s: %v", inst.ProjectID, err)
	}
}
