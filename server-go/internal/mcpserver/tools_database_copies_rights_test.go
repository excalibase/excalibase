package mcpserver

import (
	"net/http"
	"strings"
	"testing"
)

const accessA = "/api/projects/" + testProjectA + "/access/"

// EXC-1376: a role that may not add copies hears so before it is asked to confirm, and so does a caller
// whose rights cannot be read.
func TestSetDatabaseCopiesRefusesARoleThatMayNotGrow(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"may not set copies": {200, `{"canDelete":true,"canAdminister":true,"canSetCopies":false}`, "admin role"},
		"rights not to read": {500, `{"error":"We could not do this right now."}`, "could not check your rights"},
	} {
		routes := mysqlGrowthRoutes("1")
		routes.on(http.MethodGet, accessA, tc.status, tc.body)
		cs := session(t, routes, &recordingAudit{}, writeCaller())
		res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 3})
		text := resultText(res)
		if !res.IsError || !strings.Contains(text, tc.want) || strings.Contains(text, "mcpc_") || len(copiesBodies(routes)) != 0 {
			t.Errorf("%s: error %v, %q, bodies %v", name, res.IsError, text, copiesBodies(routes))
		}
	}
}

// The API's sentence reaches the assistant unchanged.
func TestSetDatabaseCopiesSaysTheRefusalOfTheAPI(t *testing.T) {
	const said = "You asked for 3 copies of a database on the standard plan. There is no room for this size right now."
	routes := newFakeRoutes()
	routes.on(http.MethodGet, provisionA+"/cluster", 200, `{"instances":1}`)
	routes.on(http.MethodGet, provisionA, 200, `{"databaseType":"POSTGRESQL"}`)
	routes.on(http.MethodPut, copiesA, 409, `{"error":"`+said+`","status":409}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	res := callTool(t, cs, "set_database_copies", map[string]any{"project_id": testProjectA, "copies": 3})
	if !res.IsError || !strings.Contains(resultText(res), said) {
		t.Errorf("error %v, %q", res.IsError, resultText(res))
	}
}
