package mcpserver

import (
	"net/http"
	"testing"
)

func TestListProjectDatabasesNamesAnAppOfTheSecondDatabase(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/", 200, `[{"id":"umami","name":"umami","status":"RUNNING","version":1}]`)
	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/umami/", 200, `{"id":"umami","name":"umami","version":1,"env":[{"name":"DATABASE_URL","kind":"reference","reference":{"sourceKind":"database","sourceName":"`+ledgerName+`","variable":"DATABASE_URL"}}]}`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	ledger := out["databases"].([]any)[1].(map[string]any)
	if apps, _ := ledger["apps"].([]any); len(apps) != 2 {
		t.Fatalf("apps = %v", ledger["apps"])
	}
}

// With one database the answer asks for one list of apps, as before.
func TestListProjectDatabasesAsksOneListForOneDatabase(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/projects/"+testContainer+"/services", 200,
		`[{"kind":"database","id":"`+firstDatabase+`","name":"main","status":"ACTIVE"}]`)
	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/", 500, `{"error":"not to be asked"}`)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	databases, _ := out["databases"].([]any)
	if len(databases) != 1 || databases[0].(map[string]any)["appsNote"] != nil {
		t.Fatalf("databases = %v", out)
	}
}

// Any other failure of one list is still an error: half a list would read as "no app".
func TestListProjectDatabasesFailsWhenAListOfAppsCannotBeRead(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/", 500, `{"error":"boom"}`)
	_, refused := containerSession(t, routes, writeCaller(), multiDatabaseOn()...)
	if !refused("list_project_databases", map[string]any{"project_id": testContainer}) {
		t.Fatal("a list that could not be read was answered as no app")
	}
}
