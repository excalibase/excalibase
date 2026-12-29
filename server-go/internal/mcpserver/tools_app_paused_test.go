package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

// EXC-1373: after an undone project deletion the apps that ran stay paused. An assistant is told which and how
// they are started.
func TestListAppsNamesTheAppsADeletionLeftPaused(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, projectsA+"/apps/", 200, `[{"id":"a","name":"web","status":"PAUSED","stoppedByDeletion":true,"leftForOwner":true},`+
		`{"id":"b","name":"worker","status":"ACTIVE","stoppedByDeletion":true},{"id":"c","name":"old","status":"PAUSED"},{"id":"d","name":"being-started","status":"RESUMING","stoppedByDeletion":true}]`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())

	out := structured(t, callTool(t, cs, "list_apps", map[string]any{"project_id": testProjectA}))

	note, _ := out["pausedByDeletion"].(string)
	if !strings.Contains(note, "web") || strings.Contains(note, "worker") || strings.Contains(note, "old") || strings.Contains(note, "being-started") {
		t.Errorf("note = %q, want only web named", note)
	}
	if !strings.Contains(note, "Start them") || !strings.Contains(note, "deploy_app") {
		t.Errorf("note = %q, want how to start it", note)
	}
	apps, _ := out["apps"].([]any)
	if first, _ := apps[0].(map[string]any); first["stoppedByDeletion"] != true {
		t.Errorf("app = %v, want the record carried", first)
	}
}
