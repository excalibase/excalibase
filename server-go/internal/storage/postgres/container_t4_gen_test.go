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

func TestContainerColumnMapping(t *testing.T) {
	tables := ContainerTables()
	if len(tables) != 27 {
		t.Fatalf("27 container-level tables, got %d", len(tables))
	}
	for _, table := range tables {
		want := "container_id"
		if table == "host_log_cursors" {
			want = "project_container_id"
		}
		if got := ContainerColumn(table); got != want {
			t.Errorf("%s: column %q, want %q (host_log_cursors.container_id is the Docker container)", table, got, want)
		}
	}
	if ContainerColumn("access_tokens") != "" || ContainerColumn("egress_caps") != "" {
		t.Error("only container-level tables have a container column")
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
		column := strings.Index(sql, "ALTER TABLE "+table+" ADD COLUMN IF NOT EXISTS "+ContainerColumn(table)+" TEXT")
		if column < 0 || trigger < column || backfill < trigger {
			t.Errorf("%s: want column (%d), then trigger (%d), then backfill (%d)", table, column, trigger, backfill)
		}
	}
	if strings.Contains(strings.ToUpper(sql), "EXECUTE ") && strings.Contains(sql, "format(") {
		t.Error("the compat checker bans dynamic SQL in a migration")
	}
}
