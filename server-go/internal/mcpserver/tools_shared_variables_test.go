package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const sharedA = projectsA + "/shared-variables/"

func sharedVariableRouteCases() []routeCase {
	return []routeCase{listSharedVariablesCase(), setSharedVariableCase(), deleteSharedVariableCase()}
}

func listSharedVariablesCase() routeCase {
	return routeCase{
		name: "list_shared_variables", tool: "list_shared_variables", args: map[string]any{"project_id": testProjectA},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, sharedA, 200, `{"projectId":"proj-a","valuesVisible":true,"canChange":true,"max":100,"variables":[{"name":"API_URL","value":"https://secret.test"},{"name":"STRIPE_KEY","value":"sk_live_1"}]}`)
		},
		expect: []string{"GET " + sharedA},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			names, _ := out["variables"].([]any)
			if len(names) != 2 || names[0] != "API_URL" || names[1] != "STRIPE_KEY" {
				t.Fatalf("variables = %v", out["variables"])
			}
			if body := toJSON(t, out); strings.Contains(body, "sk_live_1") || strings.Contains(body, "secret.test") {
				t.Fatalf("a value reached the AI tool: %v", out)
			}
			if note, _ := out["note"].(string); !strings.Contains(note, "${{ shared.NAME }}") {
				t.Fatalf("note = %q", note)
			}
		},
	}
}

func setSharedVariableCase() routeCase {
	return routeCase{
		name: "set_shared_variable", tool: "set_shared_variable",
		args: map[string]any{"project_id": testProjectA, "name": "STRIPE_KEY", "value": "sk_live_1"},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPut, sharedA+"STRIPE_KEY", 201, `{"name":"STRIPE_KEY","created":true}`)
		},
		expect: []string{"PUT " + sharedA + "STRIPE_KEY"},
		check: func(t *testing.T, calls []recordedCall, out map[string]any) {
			if body := calls[len(calls)-1].Body; body != `{"value":"sk_live_1"}` {
				t.Fatalf("body = %s", body)
			}
			if out["set"] != true || out["created"] != true || strings.Contains(toJSON(t, out), "sk_live_1") {
				t.Fatalf("out = %v", out)
			}
		},
	}
}

func deleteSharedVariableCase() routeCase {
	return routeCase{
		name: "delete_shared_variable", tool: "delete_shared_variable",
		args: map[string]any{"project_id": testProjectA, "name": "STRIPE_KEY"},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodDelete, sharedA+"STRIPE_KEY", 200, `{"name":"STRIPE_KEY","deleted":true}`)
		},
		expect: []string{"DELETE " + sharedA + "STRIPE_KEY"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			if note, _ := out["note"].(string); out["deleted"] != true || !strings.Contains(note, "deploy") {
				t.Fatalf("out = %v", out)
			}
		},
	}
}

func TestSharedVariableToolsRefuseAnEmptyNameBeforeTheAPI(t *testing.T) {
	routes := newFakeRoutes()
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	for _, name := range []string{"set_shared_variable", "delete_shared_variable"} {
		if res := callTool(t, cs, name, map[string]any{"project_id": testProjectA, "name": "", "value": "x"}); !res.IsError {
			t.Errorf("%s accepted an empty name", name)
		}
	}
	if len(routes.calls) != 0 {
		t.Fatalf("a refused call reached the API: %+v", routes.calls)
	}
}

func toJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSetSharedVariableWarnsThatTheValuePassesThroughTheConversation(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "set_shared_variable" && !strings.Contains(tool.Description, "passes through this conversation") {
			t.Errorf("description = %s", tool.Description)
		}
	}
}
