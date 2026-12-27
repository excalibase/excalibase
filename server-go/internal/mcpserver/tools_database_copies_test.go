package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const copiesA = provisionA + "/copies"

func databaseCopiesRouteCases() []routeCase {
	on := []features.Feature{}
	const settings = `{"tier":"STANDARD","orgTier":"STANDARD","storageSize":"5Gi","storageStart":"5Gi","storageLimit":"50Gi","storageUsedBytes":5,"instances":%d,"maxCopies":3,"cpu":"1","memory":"1Gi","parameters":{},"tunableParameters":[]}`
	return []routeCase{
		{
			name: "set_database_copies grows", tool: "set_database_copies",
			args: map[string]any{"project_id": testProjectA, "copies": 3}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, provisionA+"/cluster", 200, strings.Replace(settings, "%d", "1", 1))
				f.on(http.MethodPut, copiesA, 200, strings.Replace(settings, "%d", "3", 1))
			},
			expect: []string{"GET " + provisionA + "/cluster", "PUT " + copiesA},
			check: func(t *testing.T, calls []recordedCall, out map[string]any) {
				if body := calls[len(calls)-1].Body; !strings.Contains(body, `"copies":3`) {
					t.Fatalf("body = %s", body)
				}
				if out["instances"] != float64(3) {
					t.Fatalf("out = %v", out)
				}
			},
		},
		{
			name: "set_database_copies passes the accepted write pause on", tool: "set_database_copies",
			args: map[string]any{"project_id": testProjectA, "copies": 3, "accept_write_pause": true}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, provisionA+"/cluster", 200, strings.Replace(settings, "%d", "1", 1))
				f.on(http.MethodPut, copiesA, 200, strings.Replace(settings, "%d", "3", 1))
			},
			expect: []string{"GET " + provisionA + "/cluster", "PUT " + copiesA},
			check: func(t *testing.T, calls []recordedCall, _ map[string]any) {
				if body := calls[len(calls)-1].Body; !strings.Contains(body, `"acceptWritePause":true`) {
					t.Fatalf("body = %s", body)
				}
			},
		},
	}
}

// Off, the tool is not offered at all.
func TestSetDatabaseCopiesIsDarkWhileTheFeatureIsOff(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "set_database_copies", Arguments: map[string]any{"project_id": testProjectA, "copies": 2}})
	if err == nil && !res.IsError {
		t.Error("a dark tool answered")
	}
}
