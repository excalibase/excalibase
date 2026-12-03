package postgres

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// EXC-940 P1b: the 27 T4 triggers come from one generator. The compat checker
// bans dynamic SQL in a migration, so the file is written by Go and this test
// holds the committed file to its output.

func TestContainerTablesAreThe25ContainerLevelOnes(t *testing.T) {
	tables := ContainerTables()
	if len(tables) != 25 {
		t.Fatalf("25 container-level tables, got %d", len(tables))
	}
	// The host log shipper only ships database containers (hostlogs/shipper.go), so its
	// cursor and budget tables are per database; host_log_cursors.container_id is the Docker id.
	for _, table := range []string{"host_log_cursors", "host_log_budget"} {
		if ProjectIDTables[table] != ScopeDatabase {
			t.Errorf("%s ships database containers only: it is database-level", table)
		}
	}
}

// T4 copies no row: reading NEW.container_id and assigning it is all it does. A whole-row
// to_jsonb copies site_deploy_code.packed (up to ~64 MiB) twice, outside the error handler.
func TestT4ReadsAndAssignsTheColumnDirectly(t *testing.T) {
	up := GenerateContainerTablesUp()
	start := strings.Index(up, "CREATE OR REPLACE FUNCTION fill_container_id()")
	end := strings.Index(up[start:], "$$ LANGUAGE plpgsql;")
	if start < 0 || end < 0 {
		t.Fatal("fill_container_id is not generated")
	}
	function := up[start : start+end]
	for _, banned := range []string{"to_jsonb", "jsonb_populate_record", "row_to_json", "TG_ARGV"} {
		if strings.Contains(function, banned) {
			t.Errorf("fill_container_id must not use %s", banned)
		}
	}
	if !strings.Contains(function, "NEW.container_id") {
		t.Error("fill_container_id reads and assigns NEW.container_id")
	}
}

func TestGeneratedContainerMigrationMatchesCommitted(t *testing.T) {
	for name, generated := range map[string]string{
		"000140_container_tables.up.sql":   GenerateContainerTablesUp(),
		"000140_container_tables.down.sql": GenerateContainerTablesDown(),
	} {
		committed, err := os.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if generated == "" || string(committed) != generated {
			t.Errorf("%s differs from the generator output: run `go run ./cmd/gen-container-t4` in server-go", name)
		}
	}
}

func TestEveryContainerTableTriggerComesBeforeItsBackfill(t *testing.T) {
	body, err := os.ReadFile("migrations/000140_container_tables.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := regexp.MustCompile(`(?m)--.*$`).ReplaceAllString(string(body), "")
	for _, table := range ContainerTables() {
		trigger := strings.Index(sql, "CREATE TRIGGER t4_container_id BEFORE INSERT ON "+table+" ")
		backfill := strings.Index(sql, "UPDATE "+table+" t SET")
		column := strings.Index(sql, "ALTER TABLE "+table+" ADD COLUMN IF NOT EXISTS container_id TEXT")
		if column < 0 || trigger < column || backfill < trigger {
			t.Errorf("%s: want column (%d), then trigger (%d), then backfill (%d)", table, column, trigger, backfill)
		}
	}
	if strings.Contains(strings.ToUpper(sql), "EXECUTE ") && strings.Contains(sql, "format(") {
		t.Error("the compat checker bans dynamic SQL in a migration")
	}
}

func TestEveryLaterContainerTableIsClassifiedContainerLevel(t *testing.T) {
	for _, table := range LaterContainerTables() {
		if ProjectIDTables[table] != ScopeContainer {
			t.Errorf("%s is listed as a later container table but is not container-level", table)
		}
	}
	for table := range laterContainerTables {
		if ProjectIDTables[table] != ScopeContainer {
			t.Errorf("%s is named a later container table but is not classified container-level", table)
		}
	}
}
