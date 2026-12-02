package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

// EXC-965: an install with no function runtime says so to an agent, in the server's own words.
func TestFunctionTools_SayFunctionsAreNotAvailableOnThisInstall(t *testing.T) {
	const refusal = `{"error":"functions are not available on this install","code":"functions_unavailable"}`
	f := newFakeRoutes()
	f.on(http.MethodGet, projectsA+"/functions/", 503, refusal)
	f.on(http.MethodPost, projectsA+"/functions/", 503, refusal)
	cs := session(t, f, &recordingAudit{}, writeCaller())

	list := callTool(t, cs, "list_functions", map[string]any{"project_id": testProjectA})
	deploy := callTool(t, cs, "deploy_function", map[string]any{"project_id": testProjectA, "id": "hello",
		"files": []map[string]any{{"path": "index.ts", "content": "export default () => new Response('hi')"}}})

	for name, text := range map[string]string{"list_functions": resultText(list), "deploy_function": resultText(deploy)} {
		if !strings.Contains(text, "functions are not available on this install") {
			t.Errorf("%s said %q", name, text)
		}
	}
	if !list.IsError || !deploy.IsError {
		t.Fatal("a refusal must be an error result")
	}
}

// An install with no function runtime does not hand an agent a functions URL that answers 503.
func TestProjectInfoOmitsTheFunctionsURLWhenTheInstallHasNoRuntime(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/info/", 200, `{"projectId":"proj-a","projectName":"A","corsAllowedOrigins":[]}`)
	routes.on(http.MethodGet, schemaA+"/tables", 200, `[]`)
	routes.on(http.MethodGet, projectsA+"/sdk-keys/", 200, `{"keys":[]}`)
	for name, noRuntime := range map[string]bool{"no runtime": true, "runtime": false} {
		settings := testSettings
		settings.FunctionsUnavailable = noRuntime
		cs := sessionWith(t, routes, &recordingAudit{}, readOnlyCaller(), settings)
		urls, _ := structured(t, callTool(t, cs, "get_project_info", map[string]any{"project_id": testProjectA}))["endpoints"].(map[string]any)
		if _, listed := urls["functions"]; listed == noRuntime {
			t.Errorf("%s: functions URL listed = %v, endpoints %v", name, listed, urls)
		}
		if urls["graphql"] == nil {
			t.Errorf("%s: the other endpoints must stay: %v", name, urls)
		}
	}
}
