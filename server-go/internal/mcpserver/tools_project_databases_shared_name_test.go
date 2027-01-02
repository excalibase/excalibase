package mcpserver

import (
	"net/http"
	"testing"
)

// EXC-1185: two databases named alike are told apart by the value each is bound by.
func TestListProjectDatabasesTellsTwoDatabasesOfOneNameApart(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, containerRoute+"/services", 200,
		`[{"kind":"database","id":"`+firstDatabase+`","name":"shop","status":"ACTIVE"},`+
			`{"kind":"database","id":"`+secondDatabase+`","name":"ledger","status":"ACTIVE"}]`)
	routes.on(http.MethodGet, "/api/provision/", 200,
		`[{"projectId":"`+firstDatabase+`","databaseName":"app"},{"projectId":"`+secondDatabase+`","databaseName":"app"}]`)
	routes.on(http.MethodGet, firstAppsRoute, 200, `[{"id":"web","name":"web","status":"RUNNING","version":3}]`)
	routes.on(http.MethodGet, firstAppsRoute+"web/", 200, `{"id":"web","name":"web","version":3,"env":[`+
		`{"name":"LEDGER_URL","kind":"reference","reference":{"sourceKind":"database","sourceName":"`+secondDatabase+`","variable":"DATABASE_URL"}}]}`)

	routes.on(http.MethodGet, "/api/projects/"+secondDatabase+"/apps/", 200, `[]`)

	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})

	databases, _ := out["databases"].([]any)
	if len(databases) != 2 {
		t.Fatalf("databases = %v", out)
	}
	shop, ledger := databases[0].(map[string]any), databases[1].(map[string]any)
	if shop["bindName"] != "app" || ledger["bindName"] != secondDatabase {
		t.Errorf("bind names %v and %v, want app and %s", shop["bindName"], ledger["bindName"], secondDatabase)
	}
	if apps, _ := ledger["apps"].([]any); len(apps) != 1 {
		t.Errorf("apps of ledger = %v", ledger["apps"])
	}
	if apps, _ := shop["apps"].([]any); len(apps) != 0 {
		t.Errorf("apps of shop = %v", apps)
	}
}
