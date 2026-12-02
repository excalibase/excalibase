package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/go-chi/chi/v5"
)

const (
	testContainer      = "prj-aaaaaaaaaaaa"
	testOtherContainer = "prj-bbbbbbbbbbbb"
	testOtherOrg       = "org-2"
)

func storedContainers(t *testing.T, containers ...domain.Project) *fakestore.Projects {
	t.Helper()
	projects := fakestore.NewProjects()
	err := projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		for i := range containers {
			if err := w.CreateProject(context.Background(), &containers[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return projects
}

func containerFixture(t *testing.T, role string) (string, *fakestore.Instances, *fakestore.Orgs, *fakestore.Projects) {
	t.Helper()
	memberID := testutil.FixturePassword("member")
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, memberID, role)
	projects := storedContainers(t,
		domain.Project{ID: testContainer, OrgID: testOrg, Name: "shop"},
		domain.Project{ID: testOtherContainer, OrgID: testOtherOrg, Name: "theirs"})
	return memberID, fakestore.NewInstances(), orgs, projects
}

func TestContainerAccessMatrix(t *testing.T) {
	memberID, inst, orgs, projects := containerFixture(t, domain.OrgRoleViewer)
	cases := []struct {
		name    string
		project string
		user    *domain.User
		token   *domain.AccessToken
		want    int
	}{
		{"member sees the container", testContainer, memberUser(memberID), nil, http.StatusOK},
		{"anonymous", testContainer, nil, nil, http.StatusUnauthorized},
		{"container of another org is 404", testOtherContainer, memberUser(memberID), nil, http.StatusNotFound},
		{"unknown container is 404", "prj-cccccccccccc", memberUser(memberID), nil, http.StatusNotFound},
		{"a stranger gets 404", testContainer, memberUser("stranger"), nil, http.StatusNotFound},
		{"token bound to the container", testContainer, memberUser(memberID), &domain.AccessToken{ProjectID: testContainer}, http.StatusOK},
		{"token bound to another container", testContainer, memberUser(memberID), &domain.AccessToken{ProjectID: testOtherContainer}, http.StatusNotFound},
		{"token bound to a database never reaches a container", testContainer, memberUser(memberID), &domain.AccessToken{ProjectID: testProject}, http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := projectRequest(http.MethodGet, tc.project, tc.user, tc.token)
			if code := serve(t, RequireProjectAccess(inst, orgs, WithContainers(projects)), r); code != tc.want {
				t.Errorf("got %d want %d", code, tc.want)
			}
		})
	}
}

func TestContainerIdWithoutContainerStoreIs404(t *testing.T) {
	memberID, inst, orgs, _ := containerFixture(t, domain.OrgRoleViewer)
	r := projectRequest(http.MethodGet, testContainer, memberUser(memberID), nil)
	if code := serve(t, RequireProjectAccess(inst, orgs), r); code != http.StatusNotFound {
		t.Errorf("got %d want 404: the id must not resolve while containers are off", code)
	}
}

func TestContainerReadOutageIs503(t *testing.T) {
	memberID, inst, orgs, _ := containerFixture(t, domain.OrgRoleViewer)
	r := projectRequest(http.MethodGet, testContainer, memberUser(memberID), nil)
	broken := failingContainerStore{err: context.DeadlineExceeded}
	if code := serve(t, RequireProjectAccess(inst, orgs, WithContainers(broken)), r); code != http.StatusServiceUnavailable {
		t.Errorf("got %d want 503", code)
	}
}

type failingContainerStore struct{ err error }

func (f failingContainerStore) FindProject(context.Context, string) (*domain.Project, error) {
	return nil, f.err
}

func TestContainerRoleIsTheOrgRole(t *testing.T) {
	cases := []struct {
		role string
		want int
	}{
		{domain.OrgRoleViewer, http.StatusForbidden},
		{domain.OrgRoleAdmin, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.role, func(t *testing.T) {
			memberID, inst, orgs, projects := containerFixture(t, tc.role)
			gate := func(next http.Handler) http.Handler {
				return RequireProjectAccess(inst, orgs, WithContainers(projects))(RequireProjectRole(domain.OrgRoleAdmin, inst, orgs)(next))
			}
			r := projectRequest(http.MethodPost, testContainer, memberUser(memberID), nil)
			if code := serve(t, gate, r); code != tc.want {
				t.Errorf("got %d want %d", code, tc.want)
			}
		})
	}
}

func passHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func TestContainerInTeardownKeepsOnlyReadAndDelete(t *testing.T) {
	memberID := testutil.FixturePassword("member")
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, memberID, domain.OrgRoleOwner)
	projects := storedContainers(t, domain.Project{ID: testContainer, OrgID: testOrg, Name: "shop", Status: domain.ProjectDeleting})
	cases := []struct {
		method string
		want   int
	}{
		{http.MethodGet, http.StatusOK},
		{http.MethodDelete, http.StatusOK},
		{http.MethodPost, http.StatusConflict},
		{http.MethodPut, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			r := projectRequest(tc.method, testContainer, memberUser(memberID), nil)
			r.URL.Path = "/api/projects/" + testContainer
			if code := serve(t, RequireProjectAccess(fakestore.NewInstances(), orgs, WithContainers(projects)), r); code != tc.want {
				t.Errorf("got %d want %d", code, tc.want)
			}
		})
	}
}

func TestDatabaseRouteWithPrjIdIs409(t *testing.T) {
	instances := fakestore.NewInstances()
	r := chi.NewRouter()
	r.With(RequireProjectDatabase(instances)).Get("/api/projects/{projectId}/realtime/tables", passHandler().ServeHTTP)
	for _, id := range []string{testContainer} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/projects/"+id+"/realtime/tables", nil))
		if w.Code != http.StatusConflict {
			t.Errorf("%s: got %d want 409", id, w.Code)
		}
	}
}

func TestDeletedContainerIsNotFoundForEveryMethod(t *testing.T) {
	memberID := testutil.FixturePassword("member")
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, memberID, domain.OrgRoleOwner)
	projects := storedContainers(t, domain.Project{ID: testContainer, OrgID: testOrg, Name: "shop", Status: domain.ProjectDeleted})
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			r := projectRequest(method, testContainer, memberUser(memberID), nil)
			r.URL.Path = "/api/projects/" + testContainer
			if code := serve(t, RequireProjectAccess(fakestore.NewInstances(), orgs, WithContainers(projects)), r); code != http.StatusNotFound {
				t.Errorf("got %d want 404", code)
			}
		})
	}
}
