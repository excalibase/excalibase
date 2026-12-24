package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	containerOrg    = "org-1"
	containerUser   = "u-1"
	containerCreate = `{"orgId":"org-1","name":"Shop"}`
)

type containerFixture struct {
	handler  *ContainerProjectHandler
	projects *fakestore.Projects
	orgs     *fakestore.Orgs
	router   chi.Router
}

func newContainerFixture(t *testing.T, role string, limit int) *containerFixture {
	t.Helper()
	orgs := fakestore.NewOrgs()
	orgs.AddOrg(containerOrg, domain.Free)
	orgs.AddMember(containerOrg, containerUser, role)
	projects := fakestore.NewProjects()
	h := NewContainerProjectHandler(projects, orgs, func(context.Context, string) (int, error) { return limit, nil })
	router := chi.NewRouter()
	router.Post("/api/projects", h.Create)
	router.Get("/api/projects", h.List)
	router.Get("/api/projects/{projectId}/services", h.Services)
	router.Delete("/api/projects/{projectId}", h.Delete)
	return &containerFixture{handler: h, projects: projects, orgs: orgs, router: router}
}

func (f *containerFixture) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: containerUser, Role: "user"}))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w
}

func (f *containerFixture) create(t *testing.T) string {
	t.Helper()
	w := f.do(http.MethodPost, "/api/projects", containerCreate)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var view ContainerProjectView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view.ID
}

func TestCreateEmptyProject(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 1)
	id := f.create(t)
	if !domain.IsContainerID(id) {
		t.Fatalf("a container id, got %q", id)
	}
	stored, err := f.projects.FindProject(context.Background(), id)
	if err != nil || stored.Name != "Shop" || stored.OrgID != containerOrg || stored.OwnerID != containerUser || stored.Namespace != containerOrg+"-"+id {
		t.Fatalf("stored: %+v %v", stored, err)
	}
}

func TestDeveloperCannotCreateProject(t *testing.T) {
	for _, role := range []string{domain.OrgRoleDeveloper, domain.OrgRoleViewer} {
		f := newContainerFixture(t, role, 1)
		if w := f.do(http.MethodPost, "/api/projects", containerCreate); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", role, w.Code)
		}
	}
}

func TestCreateProjectRefusals(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 1)
	f.create(t)
	cases := map[string]struct {
		body string
		want int
	}{
		"limit reached":    {containerCreate, http.StatusConflict},
		"no name":          {`{"orgId":"org-1","name":" "}`, http.StatusBadRequest},
		"no org":           {`{"name":"x"}`, http.StatusBadRequest},
		"not a member":     {`{"orgId":"org-2","name":"x"}`, http.StatusForbidden},
		"malformed":        {`{`, http.StatusBadRequest},
		"unknown property": {`{"orgId":"org-1","name":"x","id":"prj-aaaaaaaaaaaa"}`, http.StatusBadRequest},
	}
	for name, tc := range cases {
		if w := f.do(http.MethodPost, "/api/projects", tc.body); w.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, tc.want)
		}
	}
}

// The refusal of a name that is too long says so, with the limit.
func TestCreateProjectNameRefusalSaysTheLimit(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 1)
	body := `{"orgId":"org-1","name":"` + strings.Repeat("a", domain.MaxProjectNameLength+1) + `"}`
	w := f.do(http.MethodPost, "/api/projects", body)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "the project name must be 1 to 100 characters") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := f.do(http.MethodPost, "/api/projects", `{"name":"x"}`); !strings.Contains(w.Body.String(), "a project needs an org") {
		t.Errorf("no org: %s", w.Body)
	}
}

func TestSuspendedOrgCannotCreateProject(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleOwner, 0)
	f.handler.SetOrgGuard(suspendedOrgGuard(containerOrg))
	if w := f.do(http.MethodPost, "/api/projects", containerCreate); w.Code != http.StatusForbidden {
		t.Errorf("%d, want 403", w.Code)
	}
}

func TestListShowsContainersOfTheCallersOrgs(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleViewer, 0)
	mine := &domain.Project{ID: "prj-aaaaaaaaaaaa", OrgID: containerOrg, Name: "Mine"}
	theirs := &domain.Project{ID: "prj-bbbbbbbbbbbb", OrgID: "org-2", Name: "Theirs"}
	for _, project := range []*domain.Project{mine, theirs} {
		_ = f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
			return w.CreateProject(context.Background(), project)
		})
	}
	w := f.do(http.MethodGet, "/api/projects", "")
	var views []ContainerProjectView
	if err := json.Unmarshal(w.Body.Bytes(), &views); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(views) != 1 || views[0].ID != mine.ID || views[0].Services == nil {
		t.Fatalf("only the caller's org: %+v", views)
	}
}

func TestDeleteKeepsServiceBackupsUnlessTheCallerSaysOtherwise(t *testing.T) {
	cases := map[string]struct {
		query  string
		want   storage.BackupChoice
		status string
	}{
		"default keeps":       {"", storage.KeepBackups, "kept"},
		"keep true":           {"?keep_backups=true", storage.KeepBackups, "kept"},
		"keep false deletes":  {"?keep_backups=false", storage.DeleteBackups, "deleted"},
		"unrelated parameter": {"?force=1", storage.KeepBackups, "kept"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newContainerFixture(t, domain.OrgRoleAdmin, 0)
			id := f.create(t)
			f.projects.HoldBackups(id)
			w := f.do(http.MethodDelete, "/api/projects/"+id+tc.query, "")
			if w.Code != http.StatusOK {
				t.Fatalf("service backups no longer refuse a delete: %d %s", w.Code, w.Body)
			}
			var body struct{ Status, Backups string }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Status != "deleted" || body.Backups != tc.status {
				t.Fatalf("body %s (%v), want backups %q", w.Body, err, tc.status)
			}
			if got, ok := f.projects.RetainedChoice(id); !ok || got != tc.want {
				t.Fatalf("the store was told %v (held %v), want %v", got, ok, tc.want)
			}
		})
	}
}

func TestDeleteRefusesAnUnreadableKeepBackupsAnswerBeforeTouchingAnything(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 0)
	id := f.create(t)
	f.projects.HoldBackups(id)
	for _, query := range []string{"?keep_backups=maybe", "?keep_backups=0", "?keep_backups=1", "?keep_backups=TRUE", "?keep_backups=", "?keep_backups=true&keep_backups=false"} {
		if w := f.do(http.MethodDelete, "/api/projects/"+id+query, ""); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s, want 400", query, w.Code, w.Body)
		}
	}
	if _, err := f.projects.FindProject(context.Background(), id); err != nil {
		t.Fatalf("a refused request must not delete the project: %v", err)
	}
}

func TestDeleteRefusesAProjectWithServices(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 0)
	id := f.create(t)
	_ = f.projects.WithV2Writer(context.Background(), func(w storage.ProjectWriter) error {
		return w.InsertDatabase(context.Background(), &domain.DatabaseInstance{ProjectID: "db-one", OrgID: containerOrg}, id)
	})
	if w := f.do(http.MethodDelete, "/api/projects/"+id, ""); w.Code != http.StatusConflict {
		t.Fatalf("%d, want 409", w.Code)
	}
	f2 := newContainerFixture(t, domain.OrgRoleAdmin, 0)
	empty := f2.create(t)
	if w := f2.do(http.MethodDelete, "/api/projects/"+empty, ""); w.Code != http.StatusOK {
		t.Fatalf("an empty project is deletable: %d %s", w.Code, w.Body)
	}
	if _, err := f2.projects.FindProject(context.Background(), empty); err == nil {
		t.Fatal("the container must be gone")
	}
}

func TestListLeavesOutADeletedContainer(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 5)
	kept := f.create(t)
	gone := f.create(t)
	ctx := context.Background()
	project, err := f.projects.FindProject(ctx, gone)
	if err != nil {
		t.Fatal(err)
	}
	project.Status = domain.ProjectDeleted
	if err := f.projects.WithV2Writer(ctx, func(w storage.ProjectWriter) error { return w.UpdateProject(ctx, project) }); err != nil {
		t.Fatal(err)
	}
	w := f.do(http.MethodGet, "/api/projects", "")
	var views []ContainerProjectView
	if err := json.Unmarshal(w.Body.Bytes(), &views); err != nil || len(views) != 1 || views[0].ID != kept {
		t.Fatalf("only the live container is listed: %s %v", w.Body, err)
	}
}

// A create at the plan's limit answers with the sentence the service builds, for the caller's own org and the
// plan's limit; the org comes from the request the membership check passed.
func TestCreateAtTheLimitAnswersTheServiceSentence(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 1)
	var askedOrg string
	var askedLimit int
	f.handler.SetLimitSentence(func(_ context.Context, orgID string, limit int) string {
		askedOrg, askedLimit = orgID, limit
		return "the sentence"
	})
	f.create(t)

	w := f.do(http.MethodPost, "/api/projects", `{"orgId":"org-1","name":"Second"}`)

	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"error":"the sentence"`) {
		t.Fatalf("%d %s, want 409 with the service's sentence", w.Code, w.Body)
	}
	if askedOrg != containerOrg || askedLimit != 1 {
		t.Fatalf("the sentence was built for org %q limit %d, want %q and 1", askedOrg, askedLimit, containerOrg)
	}
}

// Without a sentence builder the refusal is the short fixed text, still a 409.
func TestCreateAtTheLimitWithoutASentenceKeepsTheFixedText(t *testing.T) {
	f := newContainerFixture(t, domain.OrgRoleAdmin, 1)
	f.create(t)

	w := f.do(http.MethodPost, "/api/projects", `{"orgId":"org-1","name":"Second"}`)

	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "your plan's project limit is reached") {
		t.Fatalf("%d %s, want 409 with the fixed text", w.Code, w.Body)
	}
}
