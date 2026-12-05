package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
)

const bansA = projectsA + "/db-endpoint/bans/"

func dbBansRouteCases() []routeCase {
	return []routeCase{{
		name: "get_db_bans", tool: "get_db_bans", args: map[string]any{"project_id": testProjectA},
		features: []features.Feature{features.DBGuard},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, bansA, 200, `{"projectId":"proj-a","mode":"stored","max":200,"publicEnabled":true,"canChange":true,"bans":[{"cidr":"203.0.113.7/32","reason":"manual","origin":"admin","note":"scanner","createdBy":"user-1","createdAt":"2026-12-02T10:00:00Z","expiresAt":"2026-12-02T12:00:00Z","hits":0}]}`)
		},
		expect: []string{"GET " + bansA},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			bans, _ := out["bans"].([]any)
			if out["mode"] != "stored" || len(bans) != 1 {
				t.Fatalf("out = %v", out)
			}
			if note, _ := out["note"].(string); !strings.Contains(note, "Studio") {
				t.Fatalf("note = %q", note)
			}
		},
	}}
}

func TestGetDBBansIsReadOnlyAndNeverWrites(t *testing.T) {
	for _, tool := range dbBansTools() {
		if tool.access == writeTool {
			t.Errorf("%s writes: blocking an address is decided in Studio", tool.name)
		}
	}
}
