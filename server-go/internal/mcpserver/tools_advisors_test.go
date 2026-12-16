package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func advisorRouteCases() []routeCase {
	return []routeCase{{
		name: "get_advisors", tool: "get_advisors", args: map[string]any{"project_id": testProjectA},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, provisionA+"/advisors", 200, `{"engine":"postgres","findings":[{"check":"fk_without_index","category":"performance","level":"warning","object":"public.orders","message":"m","fixHint":"h","fixSql":"CREATE INDEX CONCURRENTLY ON \"public\".\"orders\" (\"customer_id\");"}],"checks":[{"id":"fk_without_index","category":"performance","status":"ran"}]}`)
		},
		expect: []string{"GET " + provisionA + "/advisors"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			findings, _ := out["findings"].([]any)
			if out["engine"] != "postgres" || len(findings) != 1 {
				t.Fatalf("out = %v", out)
			}
			if note, _ := out["note"].(string); !strings.Contains(note, "never applied") {
				t.Fatalf("note = %q", note)
			}
		},
	}}
}

func listedTools(t *testing.T, settings Settings) []string {
	t.Helper()
	cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, writeCaller(), settings)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(listed.Tools))
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestAdvisorsToolIsReadOnly(t *testing.T) {
	cs := sessionWith(t, newFakeRoutes(), &recordingAudit{}, readOnlyCaller(), testSettings)
	listed, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "get_advisors" {
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatal("get_advisors is not marked read-only")
			}
			return
		}
	}
	t.Fatal("get_advisors not offered to a read-only connection")
}
