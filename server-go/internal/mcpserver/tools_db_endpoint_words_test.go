package mcpserver

import (
	"strings"
	"testing"
)

// EXC-1660: nothing gives an app the database by itself, and create_app has no field for it.
func TestTheEndpointToolSaysHowAnAppReadsTheDatabase(t *testing.T) {
	listed, err := session(t, newFakeRoutes(), nil, Caller{}).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	offered := map[string]string{}
	for _, tool := range listed.Tools {
		offered[tool.Name] = tool.Description
	}
	text := offered["get_db_endpoint"]
	for _, step := range []string{"after create_app, call update_app with database_env", "bind_app_database", "then deploy_app"} {
		if !strings.Contains(text, step) {
			t.Errorf("get_db_endpoint does not say %q", step)
		}
	}
	for _, name := range []string{"create_app", "update_app", "bind_app_database", "deploy_app"} {
		if offered[name] == "" {
			t.Errorf("get_db_endpoint sends an agent to %s, which is not offered", name)
		}
	}
	if strings.Contains(text, "injected") || strings.Contains(text, "database_env in create_app") {
		t.Errorf("get_db_endpoint promises the variable by itself: %s", text)
	}
}
