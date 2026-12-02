//go:build integration

package postgres

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestAddressPoolDefaultsToTheDefaultPool(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if got, err := store.GetDatabaseAddressPool(ctx, "proj-never-asked"); err != nil || got != domain.DBAddressPoolDefault {
		t.Fatalf("no row = %q, %v", got, err)
	}
	window := testWindow(t, 31900, 31909)
	if _, err := store.AllocateDatabaseEndpointPort(ctx, "proj-pool", domain.DBEndpointRolePostgres, window, testQuarantine); err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetDatabaseAddressPool(ctx, "proj-pool"); err != nil || got != domain.DBAddressPoolDefault {
		t.Fatalf("new row = %q, %v", got, err)
	}
}

func TestAddressPoolIsSetListedAndSetBack(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	window := testWindow(t, 31910, 31919)
	for _, project := range []string{"proj-b", "proj-a", "proj-c"} {
		if _, err := store.AllocateDatabaseEndpointPort(ctx, project, domain.DBEndpointRolePostgres, window, testQuarantine); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.AllocateDatabaseEndpointPort(ctx, "proj-b", domain.DBEndpointRoleMongo, window, testQuarantine); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"proj-b", "proj-a"} {
		if err := store.SetDatabaseAddressPool(ctx, project, domain.DBAddressPoolQuarantine); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := store.GetDatabaseAddressPool(ctx, "proj-b"); err != nil || got != domain.DBAddressPoolQuarantine {
		t.Fatalf("isolated = %q, %v", got, err)
	}
	if got, err := store.ListIsolatedDatabases(ctx); err != nil || !reflect.DeepEqual(got, []string{"proj-a", "proj-b"}) {
		t.Fatalf("isolated list = %v, %v", got, err)
	}
	if err := store.SetDatabaseAddressPool(ctx, "proj-b", domain.DBAddressPoolDefault); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ListIsolatedDatabases(ctx); err != nil || !reflect.DeepEqual(got, []string{"proj-a"}) {
		t.Fatalf("after restore = %v, %v", got, err)
	}
}

func TestAddressPoolRefusesAnUnknownPoolAndAProjectWithNoEndpoint(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.SetDatabaseAddressPool(ctx, "proj-none", domain.DBAddressPoolQuarantine); !errors.Is(err, storage.ErrNoDatabaseEndpointRow) {
		t.Fatalf("no row = %v, want ErrNoDatabaseEndpointRow", err)
	}
	if err := store.SetDatabaseAddressPool(ctx, "proj-none", "db-a"); err == nil {
		t.Fatal("unknown pool accepted")
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO database_endpoints (project_id, address_pool) VALUES ('proj-x', 'elsewhere')`); err == nil {
		t.Fatal("the CHECK must refuse an unknown pool written around the store")
	}
}

func TestAddressPoolMigrationRollsBack(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	down := mustReadMigration(t, "000152_database_endpoint_address_pool.down.sql")
	up := mustReadMigration(t, "000152_database_endpoint_address_pool.up.sql")
	for _, statement := range []string{down, up, down, up} {
		if _, err := store.db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("migration step: %v", err)
		}
	}
}

func mustReadMigration(t *testing.T, name string) string {
	t.Helper()
	body, err := migrationsFS.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

var _ storage.DBAddressPoolStore = (*Store)(nil)
