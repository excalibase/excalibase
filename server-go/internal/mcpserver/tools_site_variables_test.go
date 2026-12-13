package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

const siteEnvA = projectsA + "/sites/s1/env"

func siteVariableRouteCases() []routeCase {
	return []routeCase{
		{
			name: "list_site_variables", tool: "list_site_variables", args: map[string]any{"project_id": testProjectA, "site_id": "s1"},
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, siteEnvA, 200, `{"vars":{"MODE":"a","KEY":"${{ shared.STRIPE }}"}}`)
			},
			expect: []string{"GET " + siteEnvA},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				vars, _ := out["variables"].(map[string]any)
				if len(vars) != 2 || vars["MODE"] != "a" || vars["KEY"] != "${{ shared.STRIPE }}" {
					t.Fatalf("variables = %v: a reference is shown as written", out["variables"])
				}
			},
		},
		{
			name: "set_site_variable", tool: "set_site_variable", args: map[string]any{"project_id": testProjectA, "site_id": "s1", "name": "MODE", "value": "b"},
			setup:  func(f *fakeRoutes) { f.on(http.MethodPut, siteEnvA+"/MODE", 200, `{"name":"MODE"}`) },
			expect: []string{"PUT " + siteEnvA + "/MODE"},
			check: func(t *testing.T, calls []recordedCall, out map[string]any) {
				if body := calls[len(calls)-1].Body; body != `{"value":"b"}` {
					t.Fatalf("body = %s", body)
				}
				if out["set"] != true || strings.Contains(toJSON(t, out), `"b"`) {
					t.Fatalf("out = %v: the value is not echoed", out)
				}
				if note, _ := out["note"].(string); !strings.Contains(note, "next deploy") {
					t.Fatalf("note = %q", note)
				}
			},
		},
		{
			name: "delete_site_variable", tool: "delete_site_variable", args: map[string]any{"project_id": testProjectA, "site_id": "s1", "name": "MODE"},
			setup:  func(f *fakeRoutes) { f.on(http.MethodDelete, siteEnvA+"/MODE", 204, ``) },
			expect: []string{"DELETE " + siteEnvA + "/MODE"},
			check: func(t *testing.T, _ []recordedCall, out map[string]any) {
				if out["deleted"] != true {
					t.Fatalf("out = %v", out)
				}
			},
		},
	}
}

func TestSiteVariableToolsRefuseAnEmptyOrDotNameBeforeTheAPI(t *testing.T) {
	routes := newFakeRoutes()
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	for _, name := range []string{"set_site_variable", "delete_site_variable"} {
		for _, bad := range []string{"", ".."} {
			if res := callTool(t, cs, name, map[string]any{"project_id": testProjectA, "site_id": "s1", "name": bad, "value": "x"}); !res.IsError {
				t.Errorf("%s accepted the name %q", name, bad)
			}
		}
	}
	if len(routes.calls) != 0 {
		t.Fatalf("calls = %v", routes.calls)
	}
}
