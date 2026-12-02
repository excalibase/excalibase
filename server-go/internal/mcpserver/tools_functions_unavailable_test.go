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
