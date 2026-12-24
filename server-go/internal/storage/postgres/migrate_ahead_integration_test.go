//go:build integration

package postgres

import (
	"fmt"
	"strings"
	"testing"
)

// EXC-906: a binary older than the schema starts, and leaves the schema alone.
func TestNewStartsWhenSchemaIsAheadOfTheBinary(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	ahead := latest + 5
	if _, err := store.seed().Exec(`UPDATE schema_migrations SET version = $1`, ahead); err != nil {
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
	ownServer(t)
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE schema_migrations SET version = $1, dirty = true`, latest+5); err != nil {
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
	ownServer(t)
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	ahead := latest + 5
	if _, err := store.seed().Exec(`UPDATE schema_migrations SET version = $1`, ahead); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`INSERT INTO schema_compat (min_binary_migration) VALUES ($1) ON CONFLICT (id) DO UPDATE SET min_binary_migration = EXCLUDED.min_binary_migration`, ahead); err != nil {
		t.Fatalf("raise floor: %v", err)
	}

	if older, err := New(store.databaseURL); err == nil {
		older.Close()
		t.Fatal("a binary below the floor must refuse to start")
	} else if !strings.Contains(err.Error(), fmt.Sprint(latest)) || !strings.Contains(err.Error(), fmt.Sprint(ahead)) {
		t.Fatalf("message must name both numbers, got %v", err)
	}

	if _, err := store.seed().Exec(`UPDATE schema_compat SET min_binary_migration = $1`, latest); err != nil {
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
	ownServer(t)
	store := testStore(t)
	latest, _ := latestKnownMigration()
	if _, err := store.seed().Exec(`DROP TABLE schema_compat`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE schema_migrations SET version = $1`, latest+1); err != nil {
		t.Fatal(err)
	}
	older, err := New(store.databaseURL)
	if err != nil {
		t.Fatalf("no floor table means no floor: %v", err)
	}
	older.Close()
}

// EXC-906: with MIGRATIONS_AT_BOOT=false a pod runs on the schema the Job left.
func TestOpenWithoutMigratingRunsOnTheCurrentSchema(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	other, err := Open(store.databaseURL, 10, false)
	if err != nil {
		t.Fatalf("a current schema must verify: %v", err)
	}
	defer other.Close()
	if _, _, err := other.MigrationVersion(); err != nil {
		t.Fatalf("the verified version must be known: %v", err)
	}
}

func TestOpenWithoutMigratingRefusesAnOlderSchemaAndLeavesItAlone(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.migrateTo(latest - 1); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(store.databaseURL, 10, false); err == nil {
		other.Close()
		t.Fatal("a pod must not start on a schema behind its release")
	} else if !strings.Contains(err.Error(), "migrate") {
		t.Fatalf("the message must say to run migrate, got %v", err)
	}
	var version uint
	if err := store.db.QueryRow(`SELECT version FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != latest-1 {
		t.Fatalf("verifying must not migrate: schema moved from %d to %d", latest-1, version)
	}

	if err := Migrate(store.databaseURL); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	other, err := Open(store.databaseURL, 10, false)
	if err != nil {
		t.Fatalf("after migrate the pod starts: %v", err)
	}
	other.Close()
}

func TestOpenWithoutMigratingAcceptsANewerSchemaAboveTheFloorOnly(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	latest, err := latestKnownMigration()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.seed().Exec(`UPDATE schema_migrations SET version = $1`, latest+3); err != nil {
		t.Fatal(err)
	}
	newer, err := Open(store.databaseURL, 10, false)
	if err != nil {
		t.Fatalf("a newer schema above the floor must verify: %v", err)
	}
	newer.Close()

	if _, err := store.seed().Exec(`INSERT INTO schema_compat (min_binary_migration) VALUES ($1) ON CONFLICT (id) DO UPDATE SET min_binary_migration = EXCLUDED.min_binary_migration`, latest+3); err != nil {
		t.Fatal(err)
	}
	if other, err := Open(store.databaseURL, 10, false); err == nil {
		other.Close()
		t.Fatal("below the floor must refuse")
	}
}

func TestMigrateOnACurrentSchemaChangesNothing(t *testing.T) {
	ownServer(t)
	store := testStore(t)
	if err := Migrate(store.databaseURL); err != nil {
		t.Fatalf("migrate on a current schema: %v", err)
	}
}

func TestMigrateFailsOnAnUnreachableDatabase(t *testing.T) {
	ownServer(t)
	if err := Migrate("postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"); err == nil {
		t.Fatal("an unreachable database must fail the Job")
	}
}
