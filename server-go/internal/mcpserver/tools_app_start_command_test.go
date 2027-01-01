package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

func TestTheStartCommandIsSetChangedAndClearedOverMCP(t *testing.T) {
	for want, command := range map[string][]string{`{"args":["node","new.js"]}`: {"node", "new.js"}, `{"args":[]}`: {}} {
		routes := newFakeRoutes()
		routes.on(http.MethodGet, projectsA+"/apps/web/", 200, storedWeb)
		routes.on(http.MethodPatch, projectsA+"/apps/web/", 200, `{"id":"web","version":8}`)
		updateSession(t, routes)(map[string]any{"start_command": command})
		if got := routes.calls[1]; got.Body != want || got.Header.Get("If-Match") != "7" {
			t.Errorf("sent %s", got.Body)
		}
	}
	routes := newFakeRoutes()
	routes.on(http.MethodPost, projectsA+"/apps/", 201, `{"id":"web","name":"web","status":"PROVISIONING"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	structured(t, callTool(t, cs, "create_app", map[string]any{"project_id": testProjectA, "name": "web", "image": "a/b:1", "start_command": []string{"node", "s.js"}}))
	if !strings.Contains(routes.calls[0].Body, `"args":["node","s.js"]`) {
		t.Errorf("created with %s", routes.calls[0].Body)
	}
}
