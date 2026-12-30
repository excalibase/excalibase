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

func mysqlGrowthRoutes(instances string) *fakeRoutes {
	f := newFakeRoutes()
	f.on(http.MethodGet, provisionA+"/cluster", 200, `{"instances":`+instances+`}`)
	f.on(http.MethodGet, provisionA, 200, `{"databaseType":"MYSQL"}`)
	f.on(http.MethodPut, copiesA, 200, `{"instances":3,"copiesFilling":true}`)
	f.on(http.MethodGet, "/api/projects/"+testProjectA+"/access/", 200, `{"canDelete":true,"canSetCopies":true}`)
	return f
}

func copiesBodies(f *fakeRoutes) []string {
	var bodies []string
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, call := range f.calls {
		if call.Method == http.MethodPut {
			bodies = append(bodies, call.Body)
		}
	}
	return bodies
}

// Growing MySQL cannot be undone: the first call changes nothing, whatever it says.
func TestSetDatabaseCopiesGrowingMySQLAsksTwice(t *testing.T) {
	routes := mysqlGrowthRoutes("1")
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	args := map[string]any{"project_id": testProjectA, "copies": 3}
	asked := structured(t, callTool(t, cs, "set_database_copies", args))
	token, _ := asked["confirmationToken"].(string)
	wouldDo, _ := asked["wouldDo"].(string)
	if asked["nothingChanged"] != true || token == "" || !strings.Contains(wouldDo, "writes stop until they are full") {
		t.Fatalf("asked = %v", asked)
	}
	if bodies := copiesBodies(routes); len(bodies) != 0 {
		t.Fatalf("the first call changed the database: %v", bodies)
	}
	args["confirmation_token"] = token
	out := structured(t, callTool(t, cs, "set_database_copies", args))
	if bodies := copiesBodies(routes); len(bodies) != 1 || !strings.Contains(bodies[0], `"acceptWritePause":true`) {
		t.Fatalf("bodies = %v", bodies)
	}
	if out["copiesFilling"] != true {
		t.Errorf("out = %v: the assistant must see that copies are still filling", out)
	}
}

func TestSetDatabaseCopiesRefusesAMadeUpConfirmation(t *testing.T) {
	routes := mysqlGrowthRoutes("1")
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 3, "confirmation_token": "mcpc_made-up"})
	if !res.IsError || len(copiesBodies(routes)) != 0 {
		t.Errorf("err %v, bodies %v", res.IsError, copiesBodies(routes))
	}
}

func databaseCopiesRouteCases() []routeCase {
	on := []features.Feature{}
	const settings = `{"tier":"STANDARD","orgTier":"STANDARD","storageSize":"5Gi","storageStart":"5Gi","storageLimit":"50Gi","storageUsedBytes":5,"instances":%d,"maxCopies":3,"cpu":"1","memory":"1Gi","parameters":{},"tunableParameters":[]}`
	return []routeCase{
		{
			name: "set_database_copies grows", tool: "set_database_copies",
			args: map[string]any{"project_id": testProjectA, "copies": 3}, features: on,
			setup: func(f *fakeRoutes) {
				f.on(http.MethodGet, provisionA+"/cluster", 200, strings.Replace(settings, "%d", "1", 1))
				f.on(http.MethodGet, provisionA, 200, `{"databaseType":"POSTGRESQL"}`)
				f.on(http.MethodPut, copiesA, 200, strings.Replace(settings, "%d", "3", 1))
			},
			expect: []string{"GET " + provisionA + "/cluster", "GET " + provisionA, "PUT " + copiesA},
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

// Off, the tool is not offered at all.
func TestSetDatabaseCopiesIsDarkWhileTheFeatureIsOff(t *testing.T) {
	cs := session(t, newFakeRoutes(), &recordingAudit{}, writeCaller())
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "set_database_copies", Arguments: map[string]any{"project_id": testProjectA, "copies": 2}})
	if err == nil && !res.IsError {
		t.Error("a dark tool answered")
	}
}

// A token is good for the project and the number of copies it was shown for.
func TestSetDatabaseCopiesConfirmationIsForOneProjectAndCount(t *testing.T) {
	routes := mysqlGrowthRoutes("1")
	other := strings.Replace(provisionA, testProjectA, testProjectB, 1)
	routes.on(http.MethodGet, other+"/cluster", 200, `{"instances":1}`)
	routes.on(http.MethodGet, other, 200, `{"databaseType":"MYSQL"}`)
	routes.on(http.MethodPut, other+"/copies", 200, `{"instances":3}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	for name, reuse := range map[string]map[string]any{
		"another project": {"project_id": testProjectB, "copies": 3},
		"another count":   {"project_id": testProjectA, "copies": 5},
	} {
		asked := structured(t, callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 3}))
		reuse["confirmation_token"] = asked["confirmationToken"]
		if res := callTool(t, cs, "set_database_copies", reuse); !res.IsError || len(copiesBodies(routes)) != 0 {
			t.Errorf("%s: err %v, bodies %v", name, res.IsError, copiesBodies(routes))
		}
	}
}
