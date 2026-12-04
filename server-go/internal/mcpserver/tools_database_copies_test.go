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
	on := []features.Feature{features.DBHA}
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
	}
}

// Removing copies drops standbys and their disks, so the tool does it only on the caller's say.
func TestSetDatabaseCopiesNeedsConsentToRemoveCopies(t *testing.T) {
	const three = `{"tier":"STANDARD","orgTier":"STANDARD","storageSize":"5Gi","storageStart":"5Gi","storageLimit":"50Gi","storageUsedBytes":5,"instances":3,"maxCopies":3,"cpu":"1","memory":"1Gi","parameters":{},"tunableParameters":[]}`
	for _, consent := range []bool{false, true} {
		routes := newFakeRoutes()
		routes.on(http.MethodGet, provisionA+"/cluster", 200, three)
		routes.on(http.MethodPut, copiesA, 200, three)
		settings := testSettings
		settings.Features = features.NewStatic(features.DBHA)
		cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
		res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 1, "accept_removing_copies": consent})
		put := false
		for _, call := range routes.calls {
			put = put || (call.Method == http.MethodPut && call.Path == copiesA)
		}
		if consent && (res.IsError || !put) {
			t.Errorf("with consent: error %v, put %v", res.IsError, put)
		}
		if !consent && (!res.IsError || put) {
			t.Errorf("without consent: error %v, put %v; want a refusal and no change", res.IsError, put)
		}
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

// A count that is no count is not met with a request for consent to remove copies: the server's own refusal is what the caller reads.
func TestSetDatabaseCopiesLeavesAnInvalidCountToTheServer(t *testing.T) {
	for _, copies := range []int{0, -1} {
		routes := newFakeRoutes()
		routes.on(http.MethodGet, provisionA+"/cluster", 200, `{"instances":3}`)
		routes.on(http.MethodPut, copiesA, 400, `{"error":"invalid copies"}`)
		settings := testSettings
		settings.Features = features.NewStatic(features.DBHA)
		cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
		res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": copies})
		if !res.IsError || strings.Contains(resultText(res), "accept_removing_copies") {
			t.Errorf("copies %d: error %v, text %q; want the server's refusal, not a request for consent", copies, res.IsError, resultText(res))
		}
	}
}

// Only an Admin may change copies: the server says no and the tool passes that on.
func TestSetDatabaseCopiesPassesOnTheServersRefusalOfAMember(t *testing.T) {
	const one = `{"tier":"STANDARD","orgTier":"STANDARD","storageSize":"5Gi","storageStart":"5Gi","storageLimit":"50Gi","storageUsedBytes":5,"instances":1,"maxCopies":3,"cpu":"1","memory":"1Gi","parameters":{},"tunableParameters":[]}`
	routes := newFakeRoutes()
	routes.on(http.MethodGet, provisionA+"/cluster", 200, one)
	routes.on(http.MethodPut, copiesA, 403, `{"error":"forbidden"}`)
	settings := testSettings
	settings.Features = features.NewStatic(features.DBHA)
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
	if res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 3}); !res.IsError {
		t.Error("a refused member change came back as a success")
	}
}

// A cluster that cannot be read stops the tool before anything is changed.
func TestSetDatabaseCopiesStopsWhenTheClusterCannotBeRead(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodGet, provisionA+"/cluster", 500, `{"error":"boom"}`)
	settings := testSettings
	settings.Features = features.NewStatic(features.DBHA)
	cs := sessionWith(t, routes, &recordingAudit{}, writeCaller(), settings)
	res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 3})
	if !res.IsError || len(routes.calls) != 1 {
		t.Errorf("error %v, %d calls; want a failure after the read alone", res.IsError, len(routes.calls))
	}
}
