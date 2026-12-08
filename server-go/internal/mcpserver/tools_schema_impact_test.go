package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const breakingImpact = `{"breaking":true,"checked":true,"advice":[` +
	`{"code":"api_column_dropped","severity":"breaking","message":"orders.total is read by the API","statement":1,"graphql":["orders.total"],"rest":["GET /orders?select=total"]},` +
	`{"code":"index_locks_writes","severity":"lock","message":"blocks writes","statement":2}]}`

func impactChanges() []any {
	return []any{
		map[string]any{"op": "drop_column", "table": "orders", "column": "total"},
		map[string]any{"op": "set_not_null", "table": "orders", "column": "note"},
	}
}

// EXC-972: the tool asks the read-only API-impact route and runs no SQL.
func TestCheckSchemaChangeAsksTheImpactRouteAndNothingElse(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, schemaA+"/api-impact", 200, breakingImpact)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "check_schema_change", map[string]any{"project_id": testProjectA, "changes": impactChanges()}))

	if len(routes.calls) != 1 || routes.calls[0].Path != schemaA+"/api-impact" || routes.calls[0].Method != http.MethodPost {
		t.Fatalf("calls = %+v", routes.calls)
	}
	var sent struct{ Changes []map[string]string }
	if err := json.Unmarshal([]byte(routes.calls[0].Body), &sent); err != nil || len(sent.Changes) != 2 || sent.Changes[0]["op"] != "drop_column" {
		t.Errorf("body = %s", routes.calls[0].Body)
	}
	if out["breaking"] != true || out["checked"] != true {
		t.Errorf("out = %v", out)
	}
	if findings, _ := out["findings"].([]any); len(findings) != 2 {
		t.Errorf("findings = %v", out["findings"])
	}
}

func TestCheckSchemaChangeGivesEachChangeASafeSequence(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, schemaA+"/api-impact", 200, breakingImpact)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "check_schema_change", map[string]any{"project_id": testProjectA, "changes": impactChanges()}))

	plan, _ := out["plan"].([]any)
	if len(plan) != 2 {
		t.Fatalf("plan = %v", out["plan"])
	}
	first, _ := plan[0].(map[string]any)
	if first["op"] != "drop_column" || first["breaking"] != true || first["severity"] != "breaking" {
		t.Errorf("first = %v", first)
	}
	for _, step := range []string{"expand", "migrate", "contract"} {
		if text, _ := first[step].(string); strings.TrimSpace(text) == "" {
			t.Errorf("%s is empty: %v", step, first)
		}
	}
	// Statement 2 only has a lock finding, so the change is not API-breaking.
	if second, _ := plan[1].(map[string]any); second["breaking"] != false || second["severity"] != "lock" {
		t.Errorf("second = %v", second)
	}
}

func TestCheckSchemaChangeNeverCallsAnAnswerSafeThatWasNotRead(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, schemaA+"/api-impact", 200, `{"breaking":false,"checked":false,"advice":[]}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "check_schema_change", map[string]any{"project_id": testProjectA, "changes": impactChanges()[:1]}))

	if out["checked"] != false || out["breaking"] != false {
		t.Fatalf("out = %v", out)
	}
	if note, _ := out["note"].(string); !strings.Contains(note, "not read") {
		t.Errorf("an unread schema says so: %v", out["note"])
	}
}

func TestCheckSchemaChangeNeedsAtLeastOneChange(t *testing.T) {
	routes := newFakeRoutes()
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	res := callTool(t, cs, "check_schema_change", map[string]any{"project_id": testProjectA, "changes": []any{}})
	if !res.IsError || len(routes.calls) != 0 {
		t.Fatalf("res = %+v calls = %+v", res, routes.calls)
	}
}

func TestCheckSchemaChangeSurfacesTheRoutesRefusal(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, schemaA+"/api-impact", 400, `{"error":"invalid schema change: table name"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	res := callTool(t, cs, "check_schema_change", map[string]any{"project_id": testProjectA,
		"changes": []any{map[string]any{"op": "drop_table", "table": "a b"}}})
	if !res.IsError {
		t.Fatalf("res = %+v", res)
	}
}

// The route sits on the write rung, so a read-only connection is not offered the tool.
func TestCheckSchemaChangeIsOfferedOnlyToAWriteCapableConnection(t *testing.T) {
	offered := func(caller Caller) bool {
		cs := session(t, newFakeRoutes(), &recordingAudit{}, caller)
		listed, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range listed.Tools {
			if tool.Name == "check_schema_change" {
				return tool.Annotations != nil && tool.Annotations.ReadOnlyHint
			}
		}
		return false
	}
	if offered(readOnlyCaller()) {
		t.Error("offered on a read-only connection")
	}
	if !offered(writeCaller()) {
		t.Error("not offered, or not marked read-only, on a write connection")
	}
}
