package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	shopDatabase   = "proj-db000001"
	ledgerDatabase = "proj-db000002"
	twoDatabases   = `[{"id":"prj-abcdefghijkl","orgId":"o","name":"shop","status":"ACTIVE","services":[` +
		`{"kind":"database","id":"proj-db000001","name":"shop","status":"ACTIVE"},` +
		`{"kind":"database","id":"proj-db000002","name":"ledger","status":"ACTIVE"},` +
		`{"kind":"app","id":"web","name":"web","status":"RUNNING"}]}]`
	oneDatabase = `[{"id":"prj-abcdefghijkl","orgId":"o","name":"shop","status":"ACTIVE","services":[` +
		`{"kind":"database","id":"proj-db000001","name":"shop","status":"ACTIVE"}]}]`
	provisionRows = `[{"projectId":"proj-db000001","projectName":"shop","status":"ACTIVE","orgId":"o","databaseName":"shop_db"},` +
		`{"projectId":"proj-db000002","projectName":"ledger","status":"ACTIVE","orgId":"o","databaseName":"ledger_db"}]`
)

func multiSession(t *testing.T, routes *fakeRoutes, on ...features.Feature) *mcp.ClientSession {
	t.Helper()
	settings := testSettings
	settings.Features = features.NewStatic(on...)
	return sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
}

// With two databases in a project, list_projects names each database beside its id and says what else the project holds, so
// an agent never picks one by id alone.
func TestListProjects_NamesEachDatabaseOfAProjectThatHoldsSeveral(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, provisionRows)
	routes.on(http.MethodGet, "/api/projects", 200, twoDatabases)
	cs := multiSession(t, routes, features.ProjectContainers, features.MultiDatabase)
	out := structured(t, callTool(t, cs, "list_projects", map[string]any{}))
	projects, _ := out["projects"].([]any)
	if len(projects) != 2 {
		t.Fatalf("projects = %v", out)
	}
	ledger := projects[1].(map[string]any)
	database, _ := ledger["database"].(map[string]any)
	container, _ := ledger["container"].(map[string]any)
	if database["id"] != ledgerDatabase || database["name"] != "ledger" || database["databaseName"] != "ledger_db" {
		t.Errorf("database = %v", database)
	}
	siblings, _ := container["databases"].([]any)
	if container["id"] != "prj-abcdefghijkl" || len(siblings) != 2 {
		t.Errorf("container = %v", container)
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "more than one database") {
		t.Errorf("no warning to confirm the database before a write: %v", out["note"])
	}
}

// One database, or the flag off: the answer is what it was, byte for byte, and no container is read.
func TestListProjects_IsUnchangedForOneDatabaseOrTheFlagOff(t *testing.T) {
	plain := newFakeRoutes()
	plain.on(http.MethodGet, "/api/provision/", 200, provisionRows)
	want := structured(t, callTool(t, session(t, plain, &recordingAudit{}, writeCaller()), "list_projects", map[string]any{}))

	one := newFakeRoutes()
	one.on(http.MethodGet, "/api/provision/", 200, provisionRows)
	one.on(http.MethodGet, "/api/projects", 200, oneDatabase)
	got := structured(t, callTool(t, multiSession(t, one, features.ProjectContainers, features.MultiDatabase), "list_projects", map[string]any{}))
	for _, entry := range got["projects"].([]any) {
		if _, has := entry.(map[string]any)["database"]; has {
			t.Errorf("a project of one database gained a database block: %v", entry)
		}
	}
	if _, has := got["note"]; has {
		t.Errorf("a note appeared with one database: %v", got["note"])
	}

	off := newFakeRoutes()
	off.on(http.MethodGet, "/api/provision/", 200, provisionRows)
	off.on(http.MethodGet, "/api/projects", 200, twoDatabases)
	flagOff := structured(t, callTool(t, multiSession(t, off, features.ProjectContainers), "list_projects", map[string]any{}))
	if len(flagOff["projects"].([]any)) != len(want["projects"].([]any)) {
		t.Errorf("flag off changed the answer: %v", flagOff)
	}
	for _, call := range off.calls {
		if call.Path == "/api/projects" {
			t.Error("the containers were read with the flag off")
		}
	}
}

// A container list that cannot be read fails the call: never an answer that silently lacks the names.
func TestListProjects_FailsWhenTheContainersCannotBeRead(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, "/api/provision/", 200, provisionRows)
	routes.on(http.MethodGet, "/api/projects", 500, `{"error":"boom"}`)
	cs := multiSession(t, routes, features.ProjectContainers, features.MultiDatabase)
	if res := callTool(t, cs, "list_projects", map[string]any{}); !res.IsError {
		t.Errorf("answered without the names: %v", res.StructuredContent)
	}
}

func TestGetProjectInfo_NamesTheDatabaseAndItsSiblings(t *testing.T) {
	routes := newFakeRoutes()
	info := "/api/projects/" + ledgerDatabase
	routes.on(http.MethodGet, info+"/info/", 200, `{"projectId":"proj-db000002","projectName":"ledger","corsAllowedOrigins":[]}`)
	routes.on(http.MethodGet, info+"/cors/", 200, `{"allowedOrigins":[],"allowWildcard":false}`)
	routes.on(http.MethodGet, "/api/schema/"+ledgerDatabase+"/tables", 200, `[]`)
	routes.on(http.MethodGet, info+"/sdk-keys/", 200, `{"keys":[]}`)
	routes.on(http.MethodGet, "/api/projects", 200, twoDatabases)
	cs := multiSession(t, routes, features.ProjectContainers, features.MultiDatabase)
	out := structured(t, callTool(t, cs, "get_project_info", map[string]any{"project_id": ledgerDatabase}))
	database, _ := out["database"].(map[string]any)
	if database["id"] != ledgerDatabase || database["name"] != "ledger" {
		t.Errorf("database = %v", database)
	}
	container, _ := out["container"].(map[string]any)
	if siblings, _ := container["databases"].([]any); len(siblings) != 2 {
		t.Errorf("container = %v", container)
	}
}

// The write tools tell the agent to confirm the database's name before a write.
func TestWriteToolsTellTheAgentToConfirmTheDatabaseName(t *testing.T) {
	cs := multiSession(t, newFakeRoutes(), features.ProjectContainers, features.MultiDatabase, features.Backfill)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"execute_sql": false, "apply_migration": false, "start_backfill": false, "list_projects": false}
	for _, tool := range tools.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = strings.Contains(tool.Description, "more than one database")
		}
	}
	for name, said := range want {
		if !said {
			t.Errorf("%s does not tell the agent to confirm the database name", name)
		}
	}
}

// A write's answer names the database it ran on once the project holds several.
func TestExecuteSQL_EchoesTheDatabaseNameWhenTheProjectHoldsSeveral(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, "/api/schema/"+ledgerDatabase+"/query", 200, `{"command":"EXEC","affectedRows":1}`)
	routes.on(http.MethodGet, "/api/projects", 200, twoDatabases)
	cs := multiSession(t, routes, features.ProjectContainers, features.MultiDatabase)
	out := structured(t, callTool(t, cs, "execute_sql", map[string]any{"project_id": ledgerDatabase, "query": "DELETE FROM t WHERE id = 1"}))
	if database, _ := out["database"].(map[string]any); database["name"] != "ledger" || database["id"] != ledgerDatabase {
		t.Errorf("answer = %v", out)
	}
}

// The single-host gap is said in the tool's text, and in the answer on a single host, where the choice is made.
func TestAddProjectDatabase_SaysTheSingleHostGap(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, containerRoute+"/databases", 202, `{"projectId":"proj-db000002","status":"PROVISIONING"}`)
	settings := testSettings
	settings.Features = features.NewStatic(features.ProjectContainers, features.MultiDatabase)
	settings.Edge = &EdgeRoute{}
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "add_project_database" && !strings.Contains(tool.Description, "share one network") {
			t.Errorf("the tool text does not say the gap: %s", tool.Description)
		}
	}
	out := structured(t, callTool(t, cs, "add_project_database", map[string]any{"project_id": testContainer, "name": "ledger", "database_type": "POSTGRESQL"}))
	if note, _ := out["singleHostNote"].(string); !strings.Contains(note, "share one network") {
		t.Errorf("answer = %v", out)
	}
}
