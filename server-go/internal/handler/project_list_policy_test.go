package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// hidingSpy is a checker that hides the projects named from the caller and allows the rest; it records
// whom it was asked for.
type hidingSpy struct {
	hidden map[string]bool
	asked  map[string]string
}

func (s *hidingSpy) ForProject(_ context.Context, userID, projectID string) func(authz.Action) bool {
	if s.asked == nil {
		s.asked = map[string]string{}
	}
	s.asked[projectID] = userID
	return func(action authz.Action) bool { return action != authz.ProjectGet || !s.hidden[projectID] }
}

func (s *hidingSpy) ForOrg(context.Context, string, string, string) func(authz.Action) bool {
	return func(authz.Action) bool { return false }
}

// The list of a caller's projects leaves out the ones the policies hide from them, the way an outsider's list leaves
// out everything, and lists all of them where the policies have no say.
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
		request := httptest.NewRequest(http.MethodGet, "/api/projects", nil)
		if tc.checker != nil {
			request = request.WithContext(policyctx.With(request.Context(), tc.checker))
		}
		recorder := f.serve(request)
		var views []ContainerProjectView
		if err := json.Unmarshal(recorder.Body.Bytes(), &views); err != nil || recorder.Code != http.StatusOK || len(views) != tc.want {
			t.Errorf("%s: %d %s, want %d projects", name, recorder.Code, recorder.Body, tc.want)
		}
		if name == "one hidden" && (len(views) != 1 || views[0].ID != visible.ID) {
			t.Errorf("listed %+v, want only the visible project", views)
		}
	}
	if spy.asked[visible.ID] != containerUser {
		t.Errorf("the checker was asked for %v, want the caller for each project", spy.asked)
	}
}

func TestInstanceListLeavesOutWhatThePoliciesHide(t *testing.T) {
	router, store := setupTestRouter(t)
	store.Create(&domain.DatabaseInstance{ProjectID: "db-seen", OrgID: "org1", Status: "ACTIVE"})
	store.Create(&domain.DatabaseInstance{ProjectID: "db-hidden", OrgID: "org1", Status: "ACTIVE"})
	spy := &hidingSpy{hidden: map[string]bool{"db-hidden": true}}
	for name, tc := range map[string]struct {
		checker policyctx.Checker
		want    int
	}{"no say": {nil, 2}, "one hidden": {spy, 1}} {
		request := httptest.NewRequest(http.MethodGet, testProvisionPrefix, nil)
		if tc.checker != nil {
			request = request.WithContext(policyctx.With(request.Context(), tc.checker))
		}
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		var listed []*domain.DatabaseInstance
		if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil || len(listed) != tc.want {
			t.Errorf("%s: %d %s, want %d instances", name, recorder.Code, recorder.Body, tc.want)
		}
		if name == "one hidden" && len(listed) == 1 && listed[0].ProjectID != "db-seen" {
			t.Errorf("listed %s, want db-seen", listed[0].ProjectID)
		}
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
