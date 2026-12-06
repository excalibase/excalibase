package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

// EXC-943: a project is a container of services. MCP reads containers and what they hold.

const (
	containerA     = "prj-aaaaaaaaaaaa"
	containerB     = "prj-bbbbbbbbbbbb"
	twoContainers  = `[{"id":"prj-aaaaaaaaaaaa","orgId":"o","name":"Shop","status":"ACTIVE","namespace":"o-prj-aaaaaaaaaaaa","services":[{"kind":"database","id":"proj-a","name":"Shop","status":"ACTIVE"},{"kind":"app","id":"web","name":"web","status":"RUNNING"}]},{"id":"prj-bbbbbbbbbbbb","orgId":"o","name":"Empty","status":"ACTIVE","services":[],"addFailure":{"kind":"capacity","message":"no room","at":"2026-12-07T01:02:03Z"}}]`
	legacyProjects = `[{"projectId":"proj-a","projectName":"A","status":"ACTIVE","orgId":"o"}]`
	servicesOfA    = `[{"kind":"database","id":"proj-a","name":"Shop","status":"ACTIVE"}]`
)

func containerSettings() Settings {
	settings := testSettings
	settings.Features = features.NewStatic(features.ProjectContainers)
	return settings
}

func containerRouteCases() []routeCase {
	on := []features.Feature{features.ProjectContainers}
	return []routeCase{
		{
			name: "list_projects with project containers on", tool: "list_projects", args: map[string]any{}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, "/api/provision/", 200, legacyProjects)
				f.on(http.MethodGet, "/api/projects", 200, twoContainers)
			},
			expect: []string{"GET /api/provision/", "GET /api/projects"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				containers, _ := out["containers"].([]any)
				if len(containers) != 2 {
					t.Fatalf("containers = %v, want both", out["containers"])
				}
				first, _ := containers[0].(map[string]any)
				services, _ := first["services"].([]any)
				if first["id"] != containerA || first["name"] != "Shop" || len(services) != 2 {
					t.Errorf("first container = %v, want its id, name and services", first)
				}
				if _, leaked := first["namespace"]; leaked {
					t.Errorf("a container shows its namespace: %v", first)
				}
				empty, _ := containers[1].(map[string]any)
				if failure, _ := empty["addFailure"].(map[string]any); failure["message"] != "no room" {
					t.Errorf("empty container = %v, want why its last add failed", empty)
				}
				if note, _ := out["containersNote"].(string); !strings.Contains(note, "project_id") {
					t.Errorf("nothing says which id the other tools take: %v", out)
				}
			},
		},
		{
			name: "list_services", tool: "list_services", args: map[string]any{"project_id": containerA}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, "/api/projects/"+containerA+"/services", 200, servicesOfA)
			},
			expect: []string{"GET /api/projects/" + containerA + "/services"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if services, _ := out["services"].([]any); len(services) != 1 {
					t.Errorf("services = %v", out["services"])
				}
			},
		},
		{
			name: "list_services by a database id", tool: "list_services", args: map[string]any{"project_id": testProjectA}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, projectsA+"/services", 200, servicesOfA)
			},
			expect: []string{"GET " + projectsA + "/services"},
		},
	}
}

func TestListProjectsReturnsContainers(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, legacyProjects)
	routes.on(http.MethodGet, "/api/projects", 200, twoContainers)
	out := structured(t, callTool(t, sessionWith(t, routes, &recordingAudit{}, writeCaller(), containerSettings()), "list_projects", map[string]any{}))
	if containers, _ := out["containers"].([]any); len(containers) != 2 {
		t.Fatalf("containers = %v", out["containers"])
	}
	if projects, _ := out["projects"].([]any); len(projects) != 1 {
		t.Fatalf("projects = %v, want the databases as before", out["projects"])
	}
}

func TestListProjectsLeavesContainersAloneWhileTheFeatureIsOff(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, legacyProjects)
	out := structured(t, callTool(t, session(t, routes, &recordingAudit{}, writeCaller()), "list_projects", map[string]any{}))
	if _, shown := out["containers"]; shown {
		t.Fatalf("containers shown with the feature off: %v", out)
	}
	for _, call := range routes.calls {
		if call.Path == "/api/projects" {
			t.Fatal("the container list was read with the feature off")
		}
	}
}

// A connection limited to one database sees the container that holds it, and no other.
func TestBoundConnectionListsOnlyItsContainer(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, `[{"projectId":"proj-a"},{"projectId":"proj-b"}]`)
	// One holds another database, and one holds an app that happens to carry the database's id.
	others := `,{"id":"prj-cccccccccccc","services":[{"kind":"database","id":"proj-b"}]},{"id":"prj-dddddddddddd","services":[{"kind":"app","id":"proj-a"}]}]`
	routes.on(http.MethodGet, "/api/projects", 200, strings.TrimSuffix(twoContainers, "]")+others)
	caller := writeCaller()
	caller.Project = testProjectA
	out := structured(t, callTool(t, sessionWith(t, routes, &recordingAudit{}, caller, containerSettings()), "list_projects", map[string]any{}))
	containers, _ := out["containers"].([]any)
	if len(containers) != 1 || containers[0].(map[string]any)["id"] != containerA {
		t.Fatalf("containers = %v, want only the one holding %s", containers, testProjectA)
	}
}

// The container list failing is an error, never a list that silently lacks them.
func TestListProjectsFailsWhenContainersCannotBeRead(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, legacyProjects)
	routes.on(http.MethodGet, "/api/projects", 500, `{"error":"the project request failed"}`)
	res := callTool(t, sessionWith(t, routes, &recordingAudit{}, writeCaller(), containerSettings()), "list_projects", map[string]any{})
	if !res.IsError {
		t.Fatalf("answered without the containers: %s", resultText(res))
	}
}

func TestListServicesOnABoundConnection(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/services", 200, servicesOfA)
	caller := readOnlyCaller()
	caller.Project = testProjectA
	cs := sessionWith(t, routes, &recordingAudit{}, caller, containerSettings())
	if out := structured(t, callTool(t, cs, "list_services", map[string]any{})); len(out["services"].([]any)) != 1 {
		t.Fatalf("its own project's services: %v", out)
	}
	for _, other := range []string{containerB, testProjectB} {
		if res := callTool(t, cs, "list_services", map[string]any{"project_id": other}); !res.IsError || !strings.Contains(resultText(res), "limited to project") {
			t.Errorf("%s: %s, want the connection's limit", other, resultText(res))
		}
	}
	if len(routes.calls) != 1 {
		t.Fatalf("a refused id reached a route: %+v", routes.calls)
	}
}

// Every other tool acts on one database, so a project's id is refused before any route, with where to look.
func TestDatabaseToolsRefuseAContainerID(t *testing.T) {
	routes := newFakeRoutes()
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), containerSettings())
	for tool, args := range map[string]map[string]any{
		"list_tables":      {"project_id": containerA},
		"execute_sql":      {"project_id": containerA, "query": "select 1"},
		"get_project_info": {"project_id": containerA},
	} {
		res := callTool(t, cs, tool, args)
		if !res.IsError || !strings.Contains(resultText(res), "list_services") {
			t.Errorf("%s: %s, want a refusal that names list_services", tool, resultText(res))
		}
	}
	if len(routes.calls) != 0 {
		t.Fatalf("a project's id reached a database route: %+v", routes.calls)
	}
}
