package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
)

// EXC-1371: a tool answers with the lines Studio shows.
func TestEndpointViewKeepsTheMigrationLines(t *testing.T) {
	sent := `{"projectId":"p-1","publicEnabled":true,"available":true,"port":5432,"migrationTools":` +
		`{"env":"SHADOW_DATABASE_URL=\"x\"","prismaConfig":"p","drizzleConfig":"d","warnings":["w"],"baseline":"b","needsCa":true}}`
	var view endpointView
	if err := json.Unmarshal([]byte(sent), &view); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(view.oneString())
	if err != nil || !strings.Contains(string(out), `"env":"SHADOW_DATABASE_URL=\"x\""`) || !strings.Contains(string(out), `"baseline":"b"`) {
		t.Fatalf("%s %v", out, err)
	}
}
