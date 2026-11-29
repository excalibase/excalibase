//go:build integration

package postgres

import "testing"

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
	latest, _ := latestKnownMigration()
	if _, err := store.db.Exec(`UPDATE schema_migrations SET version = $1, dirty = true`, latest+5); err != nil {
		t.Fatal(err)
	}
	if other, err := New(store.databaseURL); err == nil {
		other.Close()
		t.Fatal("a dirty schema must not start")
	}
}
