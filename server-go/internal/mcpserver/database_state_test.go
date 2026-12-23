package mcpserver

import (
	"net/http"
	"testing"
)

// EXC-1202: an agent is told a database is down or cannot be read, from the same field the API answers.
func TestListProjectsSaysADatabaseIsDown(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, `[{"projectId":"proj-db000001","status":"ACTIVE","orgId":"o","databaseState":"DOWN"}]`)
	routes.on(http.MethodGet, "/api/projects", 200, oneDatabase)
	out := structured(t, callTool(t, multiSession(t, routes), "list_projects", map[string]any{}))
	projects, _ := out["projects"].([]any)
	if len(projects) != 1 || projects[0].(map[string]any)["databaseState"] != "DOWN" {
		t.Fatalf("projects = %v", out)
	}
}

func TestListProjectDatabasesSaysADatabaseCannotBeRead(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, containerRoute+"/services", 200,
		`[{"kind":"database","id":"`+firstDatabase+`","name":"shop","status":"ACTIVE","databaseState":"UNKNOWN"}]`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	databases, _ := out["databases"].([]any)
	if len(databases) != 1 || databases[0].(map[string]any)["databaseState"] != "UNKNOWN" {
		t.Fatalf("databases = %v", out)
	}
}
