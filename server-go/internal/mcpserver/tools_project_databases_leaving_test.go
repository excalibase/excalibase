package mcpserver

import (
	"net/http"
	"testing"
)

// A database that is being deleted lists no apps: asking it must not cost the caller the whole answer.
func TestListProjectDatabasesDoesNotAskADatabaseBeingDeletedForApps(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/projects/"+testContainer+"/services", 200,
		`[{"kind":"database","id":"`+firstDatabase+`","name":"main","status":"PENDING_DELETION"},{"kind":"database","id":"`+secondDatabase+`","name":"ledger","status":"ACTIVE"}]`)
	routes.on(http.MethodGet, firstAppsRoute, 409, `{"error":"this project is being deleted"}`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	if databases, _ := out["databases"].([]any); len(databases) != 2 {
		t.Fatalf("databases = %v", out)
	}
}

// A database that is being restored refuses every read of its apps, and a restore that stopped stays so.
func TestListProjectDatabasesAnswersWhileOneIsBeingRestored(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/projects/"+testContainer+"/services", 200,
		`[{"kind":"database","id":"`+firstDatabase+`","name":"main","status":"ACTIVE"},{"kind":"database","id":"`+secondDatabase+`","name":"ledger","status":"RESTORING"}]`)
	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/", 409, `{"error":"project is being restored"}`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	databases, _ := out["databases"].([]any)
	if len(databases) != 2 || databases[1].(map[string]any)["appsNote"] == nil || databases[0].(map[string]any)["appsNote"] != nil {
		t.Fatalf("databases = %v", out)
	}
}

// Apps added before the project had a database are filed under a row without a database name.
func TestListProjectDatabasesAsksAProjectThatBeganWithoutADatabase(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/provision/", 200,
		`[{"projectId":"`+firstDatabase+`","noDatabase":true},{"projectId":"`+secondDatabase+`","databaseName":"`+ledgerName+`","databaseType":"POSTGRESQL"}]`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	ledger := out["databases"].([]any)[1].(map[string]any)
	if apps, _ := ledger["apps"].([]any); len(apps) != 1 {
		t.Fatalf("apps = %v", ledger["apps"])
	}
}

// A person's policy may name one database of the project: the other's apps are refused, the list is not.
func TestListProjectDatabasesAnswersAPersonWithRightsOnOneDatabase(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/", 403, `{"error":"not found"}`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	databases, _ := out["databases"].([]any)
	if len(databases) != 2 || databases[1].(map[string]any)["appsNote"] == nil {
		t.Fatalf("databases = %v", out)
	}
}
