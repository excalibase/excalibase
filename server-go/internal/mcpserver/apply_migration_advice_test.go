package mcpserver

import (
	"net/http"
	"testing"
)

// EXC-969: apply_migration shows what the checker said, beside the record.
func TestApplyMigrationKeepsTheAdviceBesideTheRecord(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, provisionA+"/migrations/", 200,
		`{"id":"m1","status":"APPLIED","sql":"CREATE INDEX i ON t (a)","advice":[{"code":"index_locks_writes","severity":"lock","message":"blocks writes","statement":1}],"safeSql":"CREATE INDEX CONCURRENTLY i ON t (a)"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "apply_migration", map[string]any{
		"project_id": testProjectA, "name": "i", "sql": "CREATE INDEX i ON t (a)"}))

	if advice, _ := out["advice"].([]any); len(advice) != 1 || out["safeQuery"] != "CREATE INDEX CONCURRENTLY i ON t (a)" {
		t.Errorf("out = %v", out)
	}
	if migration, _ := out["migration"].(map[string]any); migration["status"] != "APPLIED" {
		t.Errorf("migration = %v", out["migration"])
	}
}

func TestApplyMigrationWithoutAdviceAddsNoAdviceKeys(t *testing.T) {
	routes := newFakeRoutes()
	routes.on(http.MethodPost, provisionA+"/migrations/", 200, `{"id":"m1","status":"APPLIED","sql":"create table t()"}`)
	cs := session(t, routes, &recordingAudit{}, writeCaller())
	out := structured(t, callTool(t, cs, "apply_migration", map[string]any{"project_id": testProjectA, "name": "t", "sql": "create table t()"}))

	if _, has := out["advice"]; has {
		t.Errorf("out = %v", out)
	}
}
