package config

import (
	"slices"
	"strings"
	"testing"
)

func realtimeStatementWith(t *testing.T, fragment string) string {
	t.Helper()
	for _, statement := range DocumentDBRealtimeSQL() {
		if strings.Contains(statement, fragment) {
			return statement
		}
	}
	t.Fatalf("no realtime statement contains %q", fragment)
	return ""
}

func TestDocumentDBRealtimeSQLSplitsOnlyBetweenStatements(t *testing.T) {
	statements := DocumentDBRealtimeSQL()
	if len(statements) < 10 {
		t.Fatalf("got %d statements, want the file's every statement", len(statements))
	}
	for i, statement := range statements {
		if strings.TrimSpace(statement) == "" || strings.HasSuffix(strings.TrimSpace(statement), ";") {
			t.Fatalf("statement %d is empty or keeps its terminator: %q", i, statement)
		}
		if strings.Count(statement, "$fn$")%2 != 0 || strings.Count(statement, "$grants$")%2 != 0 {
			t.Fatalf("statement %d was cut inside a dollar-quoted body: %q", i, statement)
		}
		// CNPG's initdb job receives $$ as $.
		if strings.Contains(statement, "$$") {
			t.Fatalf("statement %d uses an untagged dollar quote: %q", i, statement)
		}
	}
}

func TestDocumentDBRealtimeSQLSetsFullIdentityOnEveryCreatedTable(t *testing.T) {
	function := realtimeStatementWith(t, "FUNCTION excalibase_documentdb.replica_identity_full()")
	for _, want := range []string{"SECURITY DEFINER", "SET search_path = pg_catalog, pg_temp", "RETURNS event_trigger",
		"pg_event_trigger_ddl_commands()", "n.nspname = 'documentdb_data'", "REPLICA IDENTITY FULL"} {
		if !strings.Contains(function, want) {
			t.Errorf("trigger function lacks %q", want)
		}
	}
	// No name filter: a reshard copy is documents_<id>_reshard.
	if strings.Contains(function, "documents_") {
		t.Errorf("trigger function filters by table name: %s", function)
	}
	trigger := realtimeStatementWith(t, "CREATE EVENT TRIGGER")
	if !strings.Contains(trigger, "ON ddl_command_end") || !strings.Contains(trigger, "WHEN TAG IN ('CREATE TABLE'") {
		t.Errorf("event trigger does not fire on created tables only: %s", trigger)
	}
	if strings.Contains(trigger, "ALTER TABLE'") {
		t.Errorf("event trigger fires on its own ALTER TABLE: %s", trigger)
	}
	realtimeStatementWith(t, "ENABLE ALWAYS")
	backfill := realtimeStatementWith(t, "$backfill$")
	if !strings.Contains(backfill, "relreplident <> 'f'") || !strings.Contains(backfill, "REPLICA IDENTITY FULL") {
		t.Errorf("existing tables are not backfilled: %s", backfill)
	}
}

func TestDocumentDBRealtimeSQLPublishesCollectionsAndCatalog(t *testing.T) {
	publication := realtimeStatementWith(t, "CREATE PUBLICATION")
	for _, want := range []string{DocumentDBWatcherPublication, "FOR TABLES IN SCHEMA documentdb_data", "TABLE documentdb_api_catalog.collections"} {
		if !strings.Contains(publication, want) {
			t.Errorf("publication lacks %q: %s", want, publication)
		}
	}
}

func TestDocumentDBRealtimeSQLGrantsTheWatcherNoDocumentTable(t *testing.T) {
	grants := realtimeStatementWith(t, "$grants$")
	for _, want := range []string{
		"GRANT SELECT, INSERT, UPDATE ON " + DocumentDBSlotOwnersTable + " TO cdc_watcher",
		"GRANT SELECT ON documentdb_api_catalog.collections TO cdc_watcher",
		// DocumentDB's planner hook resolves its own types on every function call (EXC-929).
		"GRANT USAGE ON SCHEMA documentdb_core, documentdb_api_internal TO cdc_watcher",
	} {
		if !strings.Contains(grants, want) {
			t.Errorf("grants lack %q", want)
		}
	}
	for _, statement := range DocumentDBRealtimeSQL() {
		if strings.Contains(statement, "GRANT") && strings.Contains(statement, "documentdb_data") {
			t.Errorf("a grant reaches documentdb_data: %s", statement)
		}
		if strings.Contains(statement, "ON SCHEMA excalibase_cdc") && strings.Contains(statement, "CREATE") &&
			strings.Contains(statement, "GRANT") {
			t.Errorf("the watcher may create objects: %s", statement)
		}
	}
}

func TestDocumentDBRealtimeSettingsDecodeLogically(t *testing.T) {
	settings := DocumentDBRealtimeSettings()
	if !slices.Contains(settings, Setting{Name: "wal_level", Value: "logical"}) {
		t.Fatalf("settings %v do not decode logically", settings)
	}
	names := make([]string, 0, len(settings))
	for _, setting := range settings {
		names = append(names, setting.Name)
	}
	if !slices.Contains(names, "max_replication_slots") {
		t.Fatalf("settings %v leave the slot count to chance", settings)
	}
	settings[0].Value = "changed"
	if DocumentDBRealtimeSettings()[0].Value == "changed" {
		t.Fatal("callers share the settings slice")
	}
}

func TestSplitSQLStatementsKeepsDollarQuotedBodies(t *testing.T) {
	got := splitSQLStatements("SELECT 1;\nDO $a$ BEGIN PERFORM 1; PERFORM 2; END $a$;\n-- a comment; with a semicolon\nSELECT 'x;y';\n")
	want := []string{"SELECT 1", "DO $a$ BEGIN PERFORM 1; PERFORM 2; END $a$", "SELECT 'x;y'"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}
