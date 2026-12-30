package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

var errContainerStore = errors.New("store down")

// brokenProjects fails the reads a test names, and serves the rest from the fake store.
type brokenProjects struct {
	*fakestore.Projects
	failFind, failOrgList, failServices, failOrgServices, failDelete bool
}

func (b brokenProjects) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if b.failFind {
		return nil, errContainerStore
	}
	return b.Projects.FindProject(ctx, id)
}

func (b brokenProjects) ProjectsOfOrg(ctx context.Context, orgID string) ([]domain.Project, error) {
	if b.failOrgList {
		return nil, errContainerStore
	}
	return b.Projects.ProjectsOfOrg(ctx, orgID)
}

func (b brokenProjects) ServicesOfProject(ctx context.Context, id string) ([]domain.ProjectService, error) {
	if b.failServices {
		return nil, errContainerStore
	}
	return b.Projects.ServicesOfProject(ctx, id)
}

func (b brokenProjects) ServicesOfOrg(ctx context.Context, orgID string) (map[string][]domain.ProjectService, error) {
	if b.failOrgServices {
		return nil, errContainerStore
	}
	return b.Projects.ServicesOfOrg(ctx, orgID)
}

func (b brokenProjects) WithV2Writer(ctx context.Context, fn func(storage.ProjectWriter) error) error {
	if b.failDelete {
		return errContainerStore
	}
	return b.Projects.WithV2Writer(ctx, fn)
}

func brokenFixture(t *testing.T, role string, broken brokenProjects) *containerFixture {
	t.Helper()
	f := newContainerFixture(t, role, 5)
	broken.Projects = f.projects
	h := NewContainerProjectHandler(broken, f.orgs, func(context.Context, string) (int, error) { return 5, nil })
	router := chi.NewRouter()
	router.Post("/api/projects", h.Create)
	router.Get("/api/projects", h.List)
	router.Get("/api/projects/{projectId}/services", h.Services)
	router.Delete("/api/projects/{projectId}", h.Delete)
	f.router = router
	return f
}

func TestServicesListsWhatAProjectHoldsForAViewer(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 5)
	id := "prj-aaaaaaaaaaaa"
	ctx := context.Background()
	if err := f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		if err := w.InsertDatabase(ctx, &domain.DatabaseInstance{ProjectID: "db-one", OrgID: containerOrg}, id); err != nil {
			return err
		}
		return w.CreateProject(ctx, &domain.Project{ID: id, OrgID: containerOrg, Name: "Shop"})
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{id, "db-one"} {
		w := f.do(http.MethodGet, "/api/projects/"+path+"/services", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "db-one") {
			t.Errorf("%s: %d %s, want the database listed", path, w.Code, w.Body)
		}
	}
}

func TestServicesOfAnEmptyProjectIsAnEmptyList(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 5)
	ctx := context.Background()
	_ = f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.CreateProject(ctx, &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Shop"})
	})
	if w := f.do(http.MethodGet, "/api/projects/prj-aaaaaaaaaaaa/services", ""); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestAProjectOfAnotherOrgOrUnknownIsTheSame404(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 5)
	ctx := context.Background()
	_ = f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.CreateProject(ctx, &domain.Project{ID: "prj-bbbbbbbbbbbb", OrgID: "org-2", Name: "Theirs"})
	})
	for _, id := range []string{"prj-bbbbbbbbbbbb", "prj-cccccccccccc", "db-unknown"} {
		for _, call := range []struct{ method, path string }{
			{http.MethodGet, "/api/projects/" + id + "/services"},
			{http.MethodDelete, "/api/projects/" + id},
		} {
			if w := f.do(call.method, call.path, ""); w.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404", call.method, call.path, w.Code)
			}
		}
	}
}

func TestAViewerCannotDeleteAProject(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 5)
	ctx := context.Background()
	_ = f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.CreateProject(ctx, &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Shop"})
	})
	if w := f.do(http.MethodDelete, "/api/projects/prj-aaaaaaaaaaaa", ""); w.Code != http.StatusForbidden {
		t.Fatalf("%d, want 403", w.Code)
	}
}

func TestAStoreThatCannotAnswerIsA500NotA404(t *testing.T) {
	cases := map[string]struct {
		broken       brokenProjects
		method, path string
	}{
		"find on services": {brokenProjects{failFind: true}, http.MethodGet, "/api/projects/prj-aaaaaaaaaaaa/services"},
		"list":             {brokenProjects{failOrgList: true}, http.MethodGet, "/api/projects"},
		"services read":    {brokenProjects{failServices: true}, http.MethodGet, "/api/projects/prj-aaaaaaaaaaaa/services"},
		"delete write":     {brokenProjects{failDelete: true}, http.MethodDelete, "/api/projects/prj-aaaaaaaaaaaa"},
	}
	for name, tc := range cases {
		f := brokenFixture(t, domain.OrgRoleOwner, tc.broken)
		ctx := context.Background()
		_ = f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
			return w.CreateProject(ctx, &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Shop"})
		})
		if w := f.do(tc.method, tc.path, ""); w.Code != http.StatusInternalServerError {
			t.Errorf("%s: %d, want 500", name, w.Code)
		}
	}
}

func TestAProjectListWhoseServicesCannotBeReadIsAnErrorNotProjectsWithoutServices(t *testing.T) {
	f := brokenFixture(t, domain.OrgRoleOwner, brokenProjects{failOrgServices: true})
	ctx := context.Background()
	_ = f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
		return w.CreateProject(ctx, &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Shop"})
	})
	if w := f.do(http.MethodGet, "/api/projects", ""); w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "Shop") {
		t.Fatalf("%d %s, want 500 and no project", w.Code, w.Body)
	}
}
