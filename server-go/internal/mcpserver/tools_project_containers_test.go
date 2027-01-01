package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	testContainer  = "prj-abcdefghijkl"
	containerRoute = "/api/projects/" + testContainer
)

// containerStore answers the container routes' reads: one project of one org, holding a database.
type containerStore struct {
	storage.ProjectWriteStore
}

func (containerStore) FindProject(context.Context, string) (*domain.Project, error) {
	return &domain.Project{ID: testContainer, OrgID: "org-1", Name: "shop", Status: domain.ProjectActive}, nil
}

func (containerStore) ProjectsOfOrg(context.Context, string) ([]domain.Project, error) {
	return []domain.Project{{ID: testContainer, OrgID: "org-1", Name: "shop", Status: domain.ProjectActive}}, nil
}

func (containerStore) ServicesOfProject(context.Context, string) ([]domain.ProjectService, error) {
	return []domain.ProjectService{{Kind: domain.ServiceDatabase, ID: "proj-db000001", Name: "main", Status: "ACTIVE"}}, nil
}

func (s containerStore) ServicesOfOrg(ctx context.Context, _ string) (map[string][]domain.ProjectService, error) {
	services, err := s.ServicesOfProject(ctx, testContainer)
	return map[string][]domain.ProjectService{testContainer: services}, err
}

type containerOrgs struct{}

func (containerOrgs) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	return &domain.OrgMember{OrgID: "org-1", UserID: "u", Role: domain.OrgRoleViewer}, nil
}

func (containerOrgs) FindOrgsByUser(context.Context, string) ([]*domain.Org, error) {
	return []*domain.Org{{ID: "org-1"}}, nil
}

// realContainerAnswer is what a container route answers, written by the route's own handler.
func realContainerAnswer(path string) string {
	h := handler.NewContainerProjectHandler(containerStore{}, containerOrgs{}, nil)
	router := chi.NewRouter()
	router.Get("/api/projects", h.List)
	router.Get("/api/projects/{projectId}/services", h.Services)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "u"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Body.String()
}

func projectContainerRouteCases() []routeCase {
	on := []features.Feature{}
	return []routeCase{
		{
			name: "list_project_containers", tool: "list_project_containers", args: map[string]any{}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, "/api/projects", 200, realContainerAnswer("/api/projects"))
			},
			expect: []string{"GET /api/projects"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				projects, _ := out["projects"].([]any)
				if len(projects) != 1 || projects[0].(map[string]any)["id"] != testContainer {
					t.Fatalf("out = %v", out)
				}
			},
		},
		{
			name: "list_project_services", tool: "list_project_services", args: map[string]any{"project_id": testContainer}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, containerRoute+"/services", 200, realContainerAnswer(containerRoute+"/services"))
			},
			expect: []string{"GET " + containerRoute + "/services"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				services, _ := out["services"].([]any)
				if len(services) != 1 || services[0].(map[string]any)["kind"] != "database" {
					t.Fatalf("out = %v", out)
				}
			},
		},
		{
			name: "add_project_database", tool: "add_project_database", features: on,
			args: map[string]any{"project_id": testContainer, "name": "main", "database_type": "POSTGRESQL"},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodPost, containerRoute+"/databases", 202, addedDatabaseAnswer())
			},
			expect: []string{"POST " + containerRoute + "/databases"},
			check: func(t *testing.T, calls []recordedCall, out map[string]any) {
				if !strings.Contains(calls[0].Body, `"projectName":"main"`) || !strings.Contains(calls[0].Body, `"databaseType":"POSTGRESQL"`) {
					t.Errorf("body = %s", calls[0].Body)
				}
				if calls[0].Header.Get("Prefer") != "respond-async" {
					t.Errorf("the add waits for the build: Prefer = %q", calls[0].Header.Get("Prefer"))
				}
				if shown, _ := json.Marshal(out); strings.Contains(string(shown), "s3cret") {
					t.Errorf("the owner password reached the conversation: %v", out)
				}
				if !strings.Contains(out["poll"].(string), "list_project_services") {
					t.Errorf("no poll hint: %v", out)
				}
			},
		},
	}
}

// addedDatabaseAnswer is the 202 the add route writes: the provisioning answer plus the owner password it shows once.
func addedDatabaseAnswer() string {
	raw, _ := json.Marshal(struct {
		*domain.ProvisioningResponse
		Password string `json:"password"`
	}{&domain.ProvisioningResponse{ProjectID: "proj-db000002", ProjectName: "main", Status: "PROVISIONING"}, "s3cret-owner-password"})
	return string(raw)
}

func containerSession(t *testing.T, routes *fakeRoutes, caller Caller, on ...features.Feature) (*fakeRoutes, func(string, map[string]any) bool) {
	t.Helper()
	settings := testSettings
	settings.Offered = func(string) bool { return true }
	cs := sessionWith(t, routes, &recordingAudit{}, caller, settings)
	return routes, func(name string, args map[string]any) bool {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
		return err != nil || res.IsError
	}
}

// The route is admin-only; a refusal comes back in the route's words, and the tool does not try another way.
func TestAddProjectDatabaseSurfacesTheRoutesAdminRefusal(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, containerRoute+"/databases", 403, `{"error":"not found"}`)
	routes, refused := containerSession(t, routes, writeCaller())
	if !refused("add_project_database", map[string]any{"project_id": testContainer, "name": "main", "database_type": "POSTGRESQL"}) {
		t.Fatal("a 403 was reported as a success")
	}
	if len(routes.calls) != 1 {
		t.Errorf("calls = %d, want the one refused POST", len(routes.calls))
	}
}

// A connection limited to one project cannot list the org's projects: the route refuses a bound token, and the
// tool does not send the request at all.
func TestListProjectContainersRefusesAConnectionLimitedToOneProject(t *testing.T) {
	bound := writeCaller()
	bound.Project = testContainer
	routes, refused := containerSession(t, newFakeRoutes(), bound)
	if !refused("list_project_containers", map[string]any{}) {
		t.Error("a bound connection listed the org's projects")
	}
	if len(routes.calls) != 0 {
		t.Errorf("a bound connection reached the router: %v", routes.calls)
	}
}

// A connection limited to one project adds a database to its own project, and only there: the route decides whether it
// is the first; another project is refused before any request is sent.
func TestABoundConnectionAddsADatabaseToItsOwnProjectOnly(t *testing.T) {
	bound := writeCaller()
	bound.Project = testContainer
	routes := newFakeRoutes()
	routes.on(http.MethodPost, containerRoute+"/databases", 202, addedDatabaseAnswer())
	routes, refused := containerSession(t, routes, bound)
	if refused("add_project_database", map[string]any{"database_type": "POSTGRESQL", "postgres_version": "17"}) {
		t.Error("a bound connection could not add to its own project")
	}
	if len(routes.calls) != 1 {
		t.Fatalf("calls = %v, want the one POST on its own project", routes.calls)
	}
	if !refused("add_project_database", map[string]any{"project_id": "prj-zzzzzzzzzzzz", "database_type": "POSTGRESQL", "postgres_version": "17"}) {
		t.Error("a bound connection added to another project")
	}
	if len(routes.calls) != 1 {
		t.Errorf("a refused call reached the router: %v", routes.calls)
	}
}

func TestAddProjectDatabaseNeedsAType(t *testing.T) {
	routes, refused := containerSession(t, newFakeRoutes(), writeCaller())
	if !refused("add_project_database", map[string]any{"project_id": testContainer, "name": "main"}) {
		t.Error("an add without a type was sent")
	}
	if len(routes.calls) != 0 {
		t.Errorf("calls = %v", routes.calls)
	}
}
