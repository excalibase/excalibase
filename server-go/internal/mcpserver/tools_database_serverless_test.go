package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const serverlessA = provisionA + "/serverless"

func databaseServerlessRouteCases() []routeCase {
	return []routeCase{{
		name: "set_database_serverless", tool: "set_database_serverless",
		args: map[string]any{"project_id": testProjectA, "serverless": true}, features: []features.Feature{features.ServerlessWarmPool},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPut, serverlessA, 200, `{"tier":"FREE","orgTier":"FREE","storageSize":"5Gi","instances":1,"serverless":true,"serverlessOffered":true,"parameters":{},"tunableParameters":[]}`)
		},
		expect: []string{"PUT " + serverlessA},
		check: func(t *testing.T, calls []recordedCall, out map[string]any) {
			if !strings.Contains(calls[len(calls)-1].Body, `"serverless":true`) || out["serverless"] != true {
				t.Fatalf("body %s, out %v", calls[len(calls)-1].Body, out)
			}
		},
	}}
}

func TestSetDatabaseServerlessIsDarkWhileTheWarmPoolIsOff(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "set_database_serverless", Arguments: map[string]any{"project_id": testProjectA, "serverless": true}})
	if err == nil && !res.IsError {
		t.Error("a dark tool answered")
	}
}

func TestSetDatabaseServerlessPassesOnTheServersRefusal(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPut, serverlessA, 409, `{"error":"serverless databases are not available on this platform"}`)
	settings := testSettings
	settings.Features = features.NewStatic(features.ServerlessWarmPool)
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
	res := callTool(t, cs, "set_database_serverless", map[string]any{"project_id": testProjectA, "serverless": true})
	if !res.IsError || !strings.Contains(resultText(res), "not available") {
		t.Errorf("error %v, text %q", res.IsError, resultText(res))
	}
}
