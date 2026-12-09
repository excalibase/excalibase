package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// hidingSpy is a checker that hides the projects named from the caller and allows the rest. It counts what a list
// costs: the times it read grants (one per request), and the questions the list asked it after that.
type hidingSpy struct {
	hidden    map[string]bool
	asked     map[string]string
	lists     int
	orgsRead  []string
	listError error
}

func (s *hidingSpy) ForProject(_ context.Context, userID, projectID string) func(authz.Action) bool {
	if s.asked == nil {
		s.asked = map[string]string{}
	}
	s.asked[projectID] = userID
	return func(authz.Action) bool { return true }
}

func (s *hidingSpy) ForOrg(context.Context, string, string, string) func(authz.Action) bool {
	return func(authz.Action) bool { return false }
}

func (s *hidingSpy) ForList(_ context.Context, _ string, orgIDs []string) (policyctx.ProjectList, error) {
	s.lists++
	s.orgsRead = append(s.orgsRead, orgIDs...)
	if s.listError != nil {
		return nil, s.listError
	}
	return hidingList{hidden: s.hidden}, nil
}

type hidingList struct{ hidden map[string]bool }

func (l hidingList) Allows(_, containerID, _ string, action authz.Action) bool {
	return action != authz.ProjectGet || !l.hidden[containerID]
}

func withChecker(request *http.Request, checker policyctx.Checker) *http.Request {
	if checker == nil {
		return request
	}
	return request.WithContext(policyctx.With(request.Context(), checker))
}

// The list of a caller's projects leaves out the ones the policies hide from them, the way an outsider's list leaves
// out everything, and lists all of them where the policies have no say. The grants are read once for the request,
// whatever the number of projects, and each project is decided against them with no further read.
func TestContainerListLeavesOutWhatThePoliciesHide(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 0)
	visible := &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Visible"}
	hidden := &domain.Project{ID: "prj-cccccccccccc", OrgID: containerOrg, Name: "Hidden"}
	for _, project := range []*domain.Project{visible, hidden} {
		_ = f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.CreateProject(context.Background(), project)
		})
	}
	spy := &hidingSpy{hidden: map[string]bool{hidden.ID: true}}
	for name, tc := range map[string]struct {
		checker policyctx.Checker
		want    int
	}{"no say": {nil, 2}, "one hidden": {spy, 1}} {
		recorder := f.serve(withChecker(httptest.NewRequest(http.MethodGet, "/api/projects", nil), tc.checker))
		var views []ContainerProjectView
		if err := json.Unmarshal(recorder.Body.Bytes(), &views); err != nil || recorder.Code != http.StatusOK || len(views) != tc.want {
			t.Errorf("%s: %d %s, want %d projects", name, recorder.Code, recorder.Body, tc.want)
		}
		if name == "one hidden" && (len(views) != 1 || views[0].ID != visible.ID) {
			t.Errorf("listed %+v, want only the visible project", views)
		}
	}
	if spy.lists != 1 || len(spy.asked) != 0 {
		t.Errorf("the grants were read %d times and %d projects were asked one by one; want one read, no per-project asks", spy.lists, len(spy.asked))
	}
}

func TestContainerListOf200ProjectsReadsTheGrantsOnce(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 0)
	for i := range 200 {
		project := &domain.Project{ID: fmt.Sprintf("prj-%012d", i), OrgID: containerOrg, Name: "p"}
		_ = f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.CreateProject(context.Background(), project)
		})
	}
	spy := &hidingSpy{}
	recorder := f.serve(withChecker(httptest.NewRequest(http.MethodGet, "/api/projects", nil), spy))
	var views []ContainerProjectView
	if err := json.Unmarshal(recorder.Body.Bytes(), &views); err != nil || len(views) < 200 {
		t.Fatalf("%d, %d projects listed: %v", recorder.Code, len(views), err)
	}
	if spy.lists != 1 || len(spy.asked) != 0 {
		t.Fatalf("grants read %d times, %d one-by-one asks", spy.lists, len(spy.asked))
	}
}

// Grants that cannot be read are a 503, never a shorter list.
func TestListsWhoseGrantsCannotBeReadAnswer503(t *testing.T) {
	spy := &hidingSpy{listError: policyctx.ErrUnreadable}
	f := newContainerFixture(t, domain.OrgRoleViewer, 0)
	_ = f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Mine"})
	})
	recorder := f.serve(withChecker(httptest.NewRequest(http.MethodGet, "/api/projects", nil), spy))
	if recorder.Code != http.StatusServiceUnavailable || strings.Contains(recorder.Body.String(), "prj-aaaaaaaaaaaa") {
		t.Errorf("containers: %d %s", recorder.Code, recorder.Body)
	}
	router := instanceListRouter(t, containerSource{"db-seen": "prj-aaaaaaaaaaaa"})
	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, withChecker(httptest.NewRequest(http.MethodGet, testProvisionPrefix, nil), spy))
	if recorder.Code != http.StatusServiceUnavailable || strings.Contains(recorder.Body.String(), "db-seen") {
		t.Errorf("instances: %d %s", recorder.Code, recorder.Body)
	}
}

// containerSource is the databases of the platform and the container each belongs to.
type containerSource map[string]string

func (c containerSource) DatabaseContainers(context.Context) (map[string]string, error) {
	return c, nil
}

// instanceListRouter mounts the provision list for a caller who belongs to org1, with three databases in it.
func instanceListRouter(t *testing.T, containers DatabaseContainers) chi.Router {
	t.Helper()
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatalf("init store: %v", err)
	}
	for _, id := range []string{"db-seen", "db-hidden"} {
		store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org1", Status: "ACTIVE"})
	}
	svc := service.NewProvisioningService(store, provisioner.NewFactory(), nil)
	h := NewProvisioningHandler(svc, &adminOrgStore{member: []*domain.Org{{ID: "org1"}}})
	h.SetDatabaseContainers(containers)
	router := chi.NewRouter()
	user := &domain.User{ID: testUser1, Role: "user", Active: true}
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.SetUser(req.Context(), user)))
		})
	})
	router.Get("/api/provision/", h.ListInstances)
	return router
}

func TestInstanceListLeavesOutWhatThePoliciesHide(t *testing.T) {
	router := instanceListRouter(t, containerSource{"db-seen": "prj-aaaaaaaaaaaa", "db-hidden": "prj-cccccccccccc"})
	spy := &hidingSpy{hidden: map[string]bool{"prj-cccccccccccc": true}}
	for name, tc := range map[string]struct {
		checker policyctx.Checker
		want    int
	}{"no say": {nil, 2}, "one hidden": {spy, 1}} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, withChecker(httptest.NewRequest(http.MethodGet, testProvisionPrefix, nil), tc.checker))
		var listed []*domain.DatabaseInstance
		if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil || len(listed) != tc.want {
			t.Errorf("%s: %d %s, want %d instances", name, recorder.Code, recorder.Body, tc.want)
		}
		if name == "one hidden" && len(listed) == 1 && listed[0].ProjectID != "db-seen" {
			t.Errorf("listed %s, want db-seen", listed[0].ProjectID)
		}
	}
	if spy.lists != 1 || len(spy.asked) != 0 || len(spy.orgsRead) != 1 || spy.orgsRead[0] != "org1" {
		t.Errorf("grants read %d times for %v, %d one-by-one asks", spy.lists, spy.orgsRead, len(spy.asked))
	}
}

// A database with no container cannot be named by a policy, so with policies in play it is not listed.
func TestInstanceListWithPoliciesLeavesOutADatabaseWithNoContainer(t *testing.T) {
	router := instanceListRouter(t, containerSource{"db-seen": "prj-aaaaaaaaaaaa"})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, withChecker(httptest.NewRequest(http.MethodGet, testProvisionPrefix, nil), &hidingSpy{}))
	var listed []*domain.DatabaseInstance
	if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].ProjectID != "db-seen" {
		t.Errorf("%d %s", recorder.Code, recorder.Body)
	}
}

// A read of one container by id is checked against that container's own resource name, so a policy on the project
// reaches it and a policy on another does not.
func TestContainerReadIsCheckedAgainstTheContainerResource(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 0)
	project := &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Mine"}
	_ = f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.CreateProject(context.Background(), project)
	})
	for name, tc := range map[string]struct {
		allowedResource string
		want            int
	}{"its own name": {"project/" + project.ID, http.StatusOK}, "another project's": {"project/prj-bbbbbbbbbbbb", http.StatusForbidden}} {
		spy := &orgSpy{allow: func(resource string, _ authz.Action) bool { return resource == tc.allowedResource }}
		request := httptest.NewRequest(http.MethodGet, "/api/projects/"+project.ID+"/services", nil)
		recorder := f.serve(request.WithContext(policyctx.With(request.Context(), spy)))
		if recorder.Code != tc.want || spy.resource != "project/"+project.ID {
			t.Errorf("%s: %d, asked about %q", name, recorder.Code, spy.resource)
		}
	}
}
