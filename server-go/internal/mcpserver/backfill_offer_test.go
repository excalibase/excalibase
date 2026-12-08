package mcpserver

import (
	"net/http"
	"testing"
)

// EXC-973: an agent sees the backfill offer in the advice, in the shape start_backfill takes.
func TestExecuteSQLCheckOnlyCarriesTheBackfillOffer(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, schemaA+"/check", 200,
		`{"advice":[{"code":"bulk_write_locks_rows","severity":"lock","message":"m","statement":1,`+
			`"backfill":{"sql":"UPDATE t SET a = 1","batchSize":1000,"pauseMs":0}}]}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "execute_sql", map[string]any{"project_id": testProjectA, "query": "UPDATE t SET a = 1", "check_only": true}))

	advice, _ := out["advice"].([]any)
	if len(advice) != 1 {
		t.Fatalf("out = %v", out)
	}
	offer, _ := advice[0].(map[string]any)["backfill"].(map[string]any)
	if offer["sql"] != "UPDATE t SET a = 1" || offer["batchSize"] != float64(1000) || offer["pauseMs"] != float64(0) {
		t.Errorf("offer = %v", offer)
	}
	if len(routes.calls) != 1 || routes.calls[0].Path != schemaA+"/check" {
		t.Errorf("an offer must not start anything: %+v", routes.calls)
	}
}
