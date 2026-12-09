package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	bindingOrg      = "org1"
	bindingFirst    = "proj-firstkey0001"
	bindingOther    = "proj-otherkey0002"
	bindingFirstBox = "prj-aaaaaaaaaaaa"
	bindingOtherBox = "prj-bbbbbbbbbbbb"
)

type bindingOrgStore struct {
	storage.OrgStore
	listed []string
}

func (s *bindingOrgStore) GetOrgMember(_ context.Context, orgID, userID string) (*domain.OrgMember, error) {
	return &domain.OrgMember{OrgID: orgID, UserID: userID, Role: domain.OrgRoleAdmin}, nil
}

func (s *bindingOrgStore) ListProjectMembers(_ context.Context, projectID string) ([]*domain.ProjectMember, error) {
	s.listed = append(s.listed, projectID)
	return []*domain.ProjectMember{{ProjectID: projectID, OrgID: bindingOrg, UserID: "someone", Role: "viewer"}}, nil
}

// bindingInstances owns the two databases of the org; with containers it also reads them,
// as the Postgres store does. Like it, it finds an instance by its database key
// (database_instances.project_id) only: a container id names no row, so it is not found.
type bindingInstances struct {
	storage.InstanceStore
	bindingContainers
}

func (bindingInstances) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	return findInstanceByDatabaseKey(projectID)
}

func findInstanceByDatabaseKey(projectID string) (*domain.DatabaseInstance, error) {
	if projectID != bindingFirst && projectID != bindingOther {
		return nil, nil
	}
	return &domain.DatabaseInstance{ProjectID: projectID, OrgID: bindingOrg}, nil
}

// bindingContainers holds two containers, one database in each.
type bindingContainers struct{}

func (bindingContainers) FindProject(_ context.Context, id string) (*domain.Project, error) {
	if id != bindingFirstBox && id != bindingOtherBox {
		return nil, storage.ErrContainerNotFound
	}
	return &domain.Project{ID: id, OrgID: bindingOrg}, nil
}

func (b bindingContainers) ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error) {
	switch databaseID {
	case bindingFirst:
		return b.FindProject(ctx, bindingFirstBox)
	case bindingOther:
		return b.FindProject(ctx, bindingOtherBox)
	}
	return nil, storage.ErrContainerNotFound
}

func listMembersAs(boundTo, pathProject string, withContainers bool) (int, *bindingOrgStore) {
	store := &bindingOrgStore{}
	h := NewOrgHandler(store, nil)
	if withContainers {
		h.SetInstanceStore(bindingInstances{})
	} else {
		h.SetInstanceStore(instancesOnly{})
	}
	r := chi.NewRouter()
	r.Get("/api/orgs/{orgId}/projects/{projectId}/members/", h.ListProjectMembers)
	req := httptest.NewRequest(http.MethodGet, "/api/orgs/"+bindingOrg+"/projects/"+pathProject+"/members/", nil)
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "caller", Role: "user"})
	ctx = auth.SetToken(ctx, &domain.AccessToken{TokenHash: "pat", Scopes: auth.ScopeRead, ProjectID: boundTo})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	return w.Code, store
}

func TestListProjectMembers_ATokenBoundToOneProjectCannotListAnothers(t *testing.T) {
	for name, tc := range map[string]struct{ bound, path string }{
		"another database key":        {bindingFirst, bindingOther},
		"a container of its own org":  {bindingFirstBox, bindingOther},
		"a database key vs container": {bindingFirst, bindingOtherBox},
	} {
		t.Run(name, func(t *testing.T) {
			code, store := listMembersAs(tc.bound, tc.path, true)
			if code != http.StatusNotFound || len(store.listed) != 0 {
				t.Fatalf("status %d, members read for %v", code, store.listed)
			}
		})
	}
}

func TestListProjectMembers_ATokenBoundToOneProjectListsItsOwnUnderEitherBinding(t *testing.T) {
	for name, tc := range map[string]struct{ bound, path string }{
		"the same key": {bindingFirst, bindingFirst},
		"bound to a container, path its database": {bindingFirstBox, bindingFirst},
	} {
		t.Run(name, func(t *testing.T) {
			if code, _ := listMembersAs(tc.bound, tc.path, true); code != http.StatusOK {
				t.Fatalf("status %d, want 200", code)
			}
		})
	}
}

// The route names the project by its database key: the org check reads database_instances.project_id,
// which a container id is not in. So a container id in the path is 404 for everyone, bound or not.
func TestListProjectMembers_AContainerIdInThePathIsNotFoundForEveryone(t *testing.T) {
	for name, bound := range map[string]string{
		"bound to its database key": bindingFirst, "bound to the container": bindingFirstBox, "not bound": "",
	} {
		t.Run(name, func(t *testing.T) {
			if code, store := listMembersAs(bound, bindingFirstBox, true); code != http.StatusNotFound || len(store.listed) != 0 {
				t.Fatalf("status %d, members read for %v", code, store.listed)
			}
		})
	}
}

func TestListProjectMembers_ADifferentSpellingIsRefusedWhenNoContainerStoreIsWired(t *testing.T) {
	if code, store := listMembersAs(bindingFirst, bindingFirstBox, false); code != http.StatusNotFound || len(store.listed) != 0 {
		t.Fatalf("status %d, members read for %v; an unproven binding must be refused", code, store.listed)
	}
}

func TestListProjectMembers_AnUnboundTokenListsAnyProjectOfItsOrg(t *testing.T) {
	if code, _ := listMembersAs("", bindingOther, true); code != http.StatusOK {
		t.Fatalf("status %d, want 200", code)
	}
}

// instancesOnly is an instance store that reads no containers.
type instancesOnly struct{ storage.InstanceStore }

func (instancesOnly) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	return findInstanceByDatabaseKey(projectID)
}
