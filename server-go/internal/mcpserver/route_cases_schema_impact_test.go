package mcpserver

import "net/http"

func schemaImpactRouteCases() []routeCase {
	return []routeCase{{
		name: "check_schema_change", tool: "check_schema_change", args: map[string]any{"project_id": testProjectA,
			"changes": []any{map[string]any{"op": "drop_column", "table": "orders", "column": "total"}}},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPost, schemaA+"/api-impact", 200, `{"breaking":false,"checked":true,"advice":[]}`)
		},
		expect: []string{"POST " + schemaA + "/api-impact"},
	}}
}
