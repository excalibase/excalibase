package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func appPreviewRouteCases() []routeCase {
	on := []features.Feature{features.AppPreviews}
	return []routeCase{
		{
			name: "list_app_previews", tool: "list_app_previews", args: map[string]any{"project_id": testProjectA, "app_id": "web"},
			features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, projectsA+"/apps/web/previews", 200,
					`{"mode":"pull-requests","databaseRead":true,"previews":[{"id":"p1","number":7,"hostname":"pv--abc.apps.test","status":"READY"}],"used":1,"max":2,`+
						`"variables":[{"name":"STRIPE_KEY","from":"own","kind":"secret"},{"name":"MODE","from":"own","kind":"literal","value":"x"}]}`)
			},
			expect: []string{"GET " + projectsA + "/apps/web/previews"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if previews, _ := out["previews"].([]any); len(previews) != 1 || out["max"] == nil {
					t.Fatalf("out = %v", out)
				}
				if out["databaseRead"] != true {
					t.Fatalf("the tool hides that previews may read the database: %v", out)
				}
				if _, leaked := out["variables"]; leaked {
					t.Fatalf("the tool passes preview variables on: %v", out)
				}
			},
		},
		{
			name: "set_app_preview_mode", tool: "set_app_preview_mode", args: map[string]any{"project_id": testProjectA, "app_id": "web", "mode": "pull-requests"},
			features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodPut, projectsA+"/apps/web/previews/mode", 200, `{"mode":"pull-requests"}`)
			},
			expect: []string{"PUT " + projectsA + "/apps/web/previews/mode"},
			check: func(t *testing.T, calls []recordedCall, _ map[string]any) {
				if !strings.Contains(calls[0].Body, `"mode":"pull-requests"`) {
					t.Errorf("body = %s", calls[0].Body)
				}
			},
		},
		{
			name: "remove_app_preview", tool: "remove_app_preview", args: map[string]any{"project_id": testProjectA, "app_id": "web", "preview_id": "p1"},
			features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodDelete, projectsA+"/apps/web/previews/p1", 204, ``)
			},
			expect: []string{"DELETE " + projectsA + "/apps/web/previews/p1"},
		},
	}
}

// Every app preview tool passes the server's refusal on, and checks its ids before calling anything.
func TestAppPreviewToolsPassRefusalsOn(t *testing.T) {
	settings := testSettings
	settings.Features = features.NewStatic(features.AppPreviews)
	f := newFakeRoutes()
	f.on(http.MethodGet, projectsA+"/apps/web/previews", 503, `{"error":"git builds are not offered on this install"}`)
	f.on(http.MethodPut, projectsA+"/apps/web/previews/mode", 403, `{"error":"developer role required"}`)
	f.on(http.MethodDelete, projectsA+"/apps/web/previews/p1", 409, `{"error":"this preview is being removed"}`)
	cs := sessionWith(t, f, &recordingAudit{}, writeCaller(), settings)
	for tool, args := range map[string]map[string]any{
		"list_app_previews":    {"project_id": testProjectA, "app_id": "web"},
		"set_app_preview_mode": {"project_id": testProjectA, "app_id": "web", "mode": "off"},
		"remove_app_preview":   {"project_id": testProjectA, "app_id": "web", "preview_id": "p1"},
	} {
		if res := callTool(t, cs, tool, args); !res.IsError {
			t.Errorf("%s: result = %s, want the refusal", tool, resultText(res))
		}
	}
	calls := len(f.calls)
	for tool, args := range map[string]map[string]any{
		"list_app_previews":    {"project_id": testProjectA, "app_id": ".."},
		"set_app_preview_mode": {"project_id": testProjectA, "app_id": "..", "mode": "off"},
		"remove_app_preview":   {"project_id": testProjectA, "app_id": "web", "preview_id": ".."},
	} {
		if res := callTool(t, cs, tool, args); !res.IsError {
			t.Errorf("%s: a bad id was accepted: %s", tool, resultText(res))
		}
	}
	if len(f.calls) != calls {
		t.Fatalf("a bad id reached the API: %v", f.calls[calls:])
	}
}

// What widens a preview's reach (opt-ins, variables, secrets) is an Admin's choice in Studio, never a tool.
func TestNoAppPreviewToolWidensAPreview(t *testing.T) {
	for _, forbidden := range []string{"set_app_preview_access", "set_app_preview_variables", "set_app_preview_secret"} {
		for _, entry := range catalogue() {
			if entry.name == forbidden {
				t.Errorf("%s exists", forbidden)
			}
		}
	}
}
