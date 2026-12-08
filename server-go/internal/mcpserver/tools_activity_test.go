package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

func activityRouteCases() []routeCase {
	return []routeCase{{
		name: "get_running_queries", tool: "get_running_queries", args: map[string]any{"project_id": testProjectA},
		features: []features.Feature{features.QueryActivity},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, provisionA+"/activity/", 200, `{"engine":"postgresql","total":2,"canCancel":true,"canExplain":true,`+
				`"sessions":[{"pid":7,"state":"idle in transaction","lastStatement":true,"statementAvailable":true,"statement":"UPDATE t SET a = $1"}],`+
				`"locks":[{"pid":7,"state":"idle in transaction"}]}`)
		},
		expect: []string{"GET " + provisionA + "/activity/"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			if out["total"] != float64(2) || out["sessions"] == nil || out["locks"] == nil {
				t.Errorf("the report is cut: %v", out)
			}
			if _, leaked := out["canCancel"]; leaked {
				t.Errorf("what the web caller may do is not for an agent: %v", out)
			}
			note, _ := out["next"].(string)
			if !strings.Contains(note, "Studio") || !strings.Contains(strings.ToLower(note), "cancel") {
				t.Errorf("no word on where to cancel: %q", note)
			}
		},
	}}
}
