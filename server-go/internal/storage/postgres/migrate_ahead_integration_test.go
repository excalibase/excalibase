//go:build integration

package postgres

import (
	"fmt"
	"strings"
	"testing"
)

// EXC-906: a binary older than the schema starts, and leaves the schema alone.
func TestNewStartsWhenSchemaIsAheadOfTheBinary(t *testing.T) {
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	ahead := latest + 5
	if _, err := store.db.Exec(`UPDATE schema_migrations SET version = $1`, ahead); err != nil {
		t.Fatalf("move schema ahead: %v", err)
	}

	older, err := New(store.databaseURL)
	if err != nil {
		t.Fatalf("a binary older than the schema must start: %v", err)
	}
	defer older.Close()

	var version uint
	if err := store.db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != ahead {
		t.Fatalf("schema version changed from %d to %d", ahead, version)
	}
}

// A dirty schema stays a startup error, whatever its version.
func TestNewRefusesADirtySchemaAheadOfTheBinary(t *testing.T) {
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`UPDATE schema_migrations SET version = $1, dirty = true`, latest+5); err != nil {
		t.Fatal(err)
	}
	if other, err := New(store.databaseURL); err == nil {
		other.Close()
		t.Fatal("a dirty schema must not start")
	}
}

// EXC-906: a contract migration raises the floor; an older binary then refuses instead of
// running on a schema that no longer has what it reads.
func TestNewRefusesBelowTheCompatibilityFloor(t *testing.T) {
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	ahead := latest + 5
	if _, err := store.db.Exec(`UPDATE schema_migrations SET version = $1`, ahead); err != nil {
		t.Fatal(err)
	}
	// The floor table comes with migration 128 on main; this release has none.
	if _, err := store.db.Exec(`CREATE TABLE schema_compat (id boolean PRIMARY KEY DEFAULT true CHECK (id), min_binary_migration integer NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec(`INSERT INTO schema_compat (min_binary_migration) VALUES ($1) ON CONFLICT (id) DO UPDATE SET min_binary_migration = EXCLUDED.min_binary_migration`, ahead); err != nil {
		t.Fatalf("raise floor: %v", err)
	}

	if older, err := New(store.databaseURL); err == nil {
		older.Close()
		t.Fatal("a binary below the floor must refuse to start")
	} else if !strings.Contains(err.Error(), fmt.Sprint(latest)) || !strings.Contains(err.Error(), fmt.Sprint(ahead)) {
		t.Fatalf("message must name both numbers, got %v", err)
	}

	if _, err := store.db.Exec(`UPDATE schema_compat SET min_binary_migration = $1`, latest); err != nil {
		t.Fatal(err)
	}
	same, err := New(store.databaseURL)
	if err != nil {
		t.Fatalf("a floor at this binary's migration lets it start: %v", err)
	}
	same.Close()
}

// A database that predates the floor table has no floor.
func TestNewStartsAheadWithoutAFloorTable(t *testing.T) {
	store := testStore(t)
	latest, _ := latestKnownMigration()
	if _, err := store.db.Exec(`UPDATE schema_migrations SET version = $1`, latest+1); err != nil {
		t.Fatal(err)
	}
	older, err := New(store.databaseURL)
	if err != nil {
		t.Fatalf("no floor table means no floor: %v", err)
	}
	older.Close()
}
