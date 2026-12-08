package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	firstDatabase  = "proj-db000001"
	secondDatabase = "proj-db000002"
	firstAppsRoute = "/api/projects/" + firstDatabase + "/apps/"
	ledgerSecret   = "ledger-owner-password"
	ledgerName     = "ledger_db"
)

func multiDatabaseOn() []features.Feature {
	return []features.Feature{features.ProjectContainers, features.MultiDatabase}
}

func twoDatabasesAnswered(f *fakeRoutes) {
	f.on(http.MethodGet, containerRoute+"/services", 200,
		`[{"kind":"database","id":"`+firstDatabase+`","name":"shop","status":"ACTIVE"},`+
			`{"kind":"database","id":"`+secondDatabase+`","name":"ledger","status":"ACTIVE"},`+
			`{"kind":"app","id":"web","name":"web","status":"RUNNING"}]`)
	f.on(http.MethodGet, "/api/provision/", 200,
		`[{"projectId":"`+firstDatabase+`","databaseName":"shop_db","databaseType":"POSTGRESQL"},`+
			`{"projectId":"`+secondDatabase+`","databaseName":"`+ledgerName+`","databaseType":"POSTGRESQL"},`+
			`{"projectId":"proj-other","databaseName":"`+ledgerName+`","databaseType":"POSTGRESQL"}]`)
	f.on(http.MethodGet, firstAppsRoute, 200, `[{"id":"web","name":"web","status":"RUNNING","version":3}]`)
	f.on(http.MethodGet, firstAppsRoute+"web/", 200, boundApp)
}

// The stored app holds a literal that looks like a password and a reference to the ledger database.
const boundApp = `{"id":"web","name":"web","version":3,"env":[` +
	`{"name":"LEDGER_PASSWORD","kind":"literal","value":"` + ledgerSecret + `"},` +
	`{"name":"LEDGER_URL","kind":"reference","reference":{"sourceKind":"database","sourceName":"` + ledgerName + `","variable":"DATABASE_URL"}}]}`

func callMultiDatabaseTool(t *testing.T, routes *fakeRoutes, name string, args map[string]any) map[string]any {
	t.Helper()
	settings := testSettings
	settings.Features = features.NewStatic(multiDatabaseOn()...)
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
	return structured(t, callTool(t, cs, name, args))
}

func TestListProjectDatabasesNamesEachDatabaseAndItsApps(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	out := callMultiDatabaseTool(t, routes, "list_project_databases", map[string]any{"project_id": testContainer})
	databases, _ := out["databases"].([]any)
	if len(databases) != 2 {
		t.Fatalf("databases = %v", out)
	}
	shop, ledger := databases[0].(map[string]any), databases[1].(map[string]any)
	if ledger["databaseName"] != ledgerName || ledger["id"] != secondDatabase {
		t.Errorf("ledger = %v", ledger)
	}
	if apps, _ := ledger["apps"].([]any); len(apps) != 1 || apps[0] != "web" {
		t.Errorf("apps of ledger = %v", ledger["apps"])
	}
	if apps, _ := shop["apps"].([]any); len(apps) != 0 {
		t.Errorf("apps of shop = %v", apps)
	}
	if shown, _ := json.Marshal(out); strings.Contains(string(shown), ledgerSecret) {
		t.Errorf("a literal of the app reached the conversation: %s", shown)
	}
}

func TestGetAppDatabasesShowsBindingsByNameNeverValues(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	out := callMultiDatabaseTool(t, routes, "get_app_databases", map[string]any{"project_id": firstDatabase, "app_id": "web"})
	bindings, _ := out["bindings"].([]any)
	if len(bindings) != 1 {
		t.Fatalf("bindings = %v", out)
	}
	binding := bindings[0].(map[string]any)
	if binding["database"] != ledgerName || binding["variable"] != "LEDGER_URL" {
		t.Errorf("binding = %v", binding)
	}
	if shown, _ := json.Marshal(out); strings.Contains(string(shown), ledgerSecret) {
		t.Errorf("a literal of the app reached the conversation: %s", shown)
	}
}

func patchesOf(routes *fakeRoutes) []recordedCall {
	var patches []recordedCall
	for _, call := range routes.calls {
		if call.Method == http.MethodPatch {
			patches = append(patches, call)
		}
	}
	return patches
}

func TestBindAppDatabaseSendsAReferenceByName(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes.on(http.MethodPatch, firstAppsRoute+"web/", 200, `{"id":"web","name":"web","version":4}`)
	callMultiDatabaseTool(t, routes, "bind_app_database",
		map[string]any{"project_id": firstDatabase, "app_id": "web", "database_name": ledgerName, "variables": []string{"PGHOST"}})
	patches := patchesOf(routes)
	if len(patches) != 1 {
		t.Fatalf("patches = %d", len(patches))
	}
	patch := patches[0]
	if patch.Header.Get("If-Match") != "3" {
		t.Errorf("If-Match = %q, want the version read", patch.Header.Get("If-Match"))
	}
	if !strings.Contains(patch.Body, `"reference":{"sourceKind":"database","sourceName":"ledger_db","variable":"PGHOST"}`) {
		t.Errorf("body = %s", patch.Body)
	}
	if !strings.Contains(patch.Body, "LEDGER_URL") {
		t.Errorf("an earlier binding was dropped: %s", patch.Body)
	}
}

// The server decides what a name may mean: a shared name, another project's database and a flag that is off
// are each its refusal, and the tool reports it without another attempt.
func TestBindAppDatabaseReportsTheServersRefusal(t *testing.T) {
	for _, refusal := range []string{
		`{"error":"unresolved reference: database ledger_db"}`,
		`{"error":"more than one database of the project has that name"}`,
	} {
		routes := newFakeRoutes()
		twoDatabasesAnswered(routes)
		routes.on(http.MethodPatch, firstAppsRoute+"web/", 422, refusal)
		routes, refused := containerSession(t, routes, writeCaller(), multiDatabaseOn()...)
		if !refused("bind_app_database", map[string]any{"project_id": firstDatabase, "app_id": "web", "database_name": ledgerName}) {
			t.Fatalf("a 422 was reported as a success: %s", refusal)
		}
		if patches := patchesOf(routes); len(patches) != 1 {
			t.Errorf("patches = %d, want the one refused", len(patches))
		}
	}
}

func TestBindAppDatabaseNeedsANameAndKnownVariables(t *testing.T) {
	routes := newFakeRoutes()
	twoDatabasesAnswered(routes)
	routes, refused := containerSession(t, routes, writeCaller(), multiDatabaseOn()...)
	if !refused("bind_app_database", map[string]any{"project_id": firstDatabase, "app_id": "web", "database_name": "  "}) {
		t.Error("a bind with no database name was accepted")
	}
	if !refused("bind_app_database", map[string]any{"project_id": firstDatabase, "app_id": "web", "database_name": ledgerName, "variables": []string{"NOT_A_VARIABLE"}}) {
		t.Error("an unknown variable was accepted")
	}
	if patches := patchesOf(routes); len(patches) != 0 {
		t.Errorf("a refused bind reached the app route: %v", patches)
	}
}

func TestMultiDatabaseToolsAreDarkAndBindIsNotOfferedReadOnly(t *testing.T) {
	_, refused := containerSession(t, newFakeRoutes(), writeCaller(), features.ProjectContainers)
	for _, name := range []string{"list_project_databases", "get_app_databases", "bind_app_database"} {
		if !refused(name, map[string]any{"project_id": testContainer, "app_id": "web", "database_name": "x"}) {
			t.Errorf("%s answered with the flag off", name)
		}
	}
	settings := testSettings
	settings.Features = features.NewStatic(multiDatabaseOn()...)
	cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, readOnlyCaller(), settings)
	listed, err := cs.ListTools(context.Background(), (*mcp.ListToolsParams)(nil))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	if names["bind_app_database"] || !names["list_project_databases"] || !names["get_app_databases"] {
		t.Errorf("read-only tools = %v", names)
	}
}

func multiDatabaseRouteCases() []routeCase {
	on := multiDatabaseOn()
	return []routeCase{
		{
			name: "list_project_databases", tool: "list_project_databases", args: map[string]any{"project_id": testContainer}, features: on,
			setup:  twoDatabasesAnswered,
			expect: []string{"GET " + containerRoute + "/services", "GET /api/provision/", "GET " + firstAppsRoute, "GET " + firstAppsRoute + "web/"},
		},
		{
			name: "get_app_databases", tool: "get_app_databases", args: map[string]any{"project_id": firstDatabase, "app_id": "web"}, features: on,
			setup:  twoDatabasesAnswered,
			expect: []string{"GET " + firstAppsRoute + "web/"},
		},
		{
			name: "bind_app_database", tool: "bind_app_database", features: on,
			args: map[string]any{"project_id": firstDatabase, "app_id": "web", "database_name": ledgerName},
			setup: func(f *fakeRoutes) {
				twoDatabasesAnswered(f)
				f.on(http.MethodPatch, firstAppsRoute+"web/", 200, `{"id":"web","name":"web","version":4}`)
			},
			expect: []string{"GET " + firstAppsRoute + "web/", "PATCH " + firstAppsRoute + "web/"},
		},
	}
}
