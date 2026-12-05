//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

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
	if err := store.SetDatabaseAddressPool(ctx, "proj-b", domain.DBAddressPoolQuarantine); err != nil {
		t.Fatal(err)
	}
	if got, err := store.GetDatabaseAddressPool(ctx, "proj-b"); err != nil || got != domain.DBAddressPoolQuarantine {
		t.Fatalf("isolated = %q, %v", got, err)
	}
	if err := store.SetDatabaseAddressPool(ctx, "proj-b", domain.DBAddressPoolQuarantine); err != nil {
		t.Fatalf("isolating the same project again = %v", err)
	}
	if got, err := store.ListIsolatedDatabases(ctx); err != nil || !reflect.DeepEqual(got, []string{"proj-b"}) {
		t.Fatalf("isolated list = %v, %v", got, err)
	}
	if err := store.SetDatabaseAddressPool(ctx, "proj-a", domain.DBAddressPoolQuarantine); !errors.Is(err, storage.ErrDBAddressPoolInUse) {
		t.Fatalf("a second database on the quarantine address = %v, want ErrDBAddressPoolInUse", err)
	}
	if err := store.SetDatabaseAddressPool(ctx, "proj-b", domain.DBAddressPoolDefault); err != nil {
		t.Fatal(err)
	}
	if got, err := store.ListIsolatedDatabases(ctx); err != nil || len(got) != 0 {
		t.Fatalf("after restore = %v, %v", got, err)
	}
	if err := store.SetDatabaseAddressPool(ctx, "proj-a", domain.DBAddressPoolQuarantine); err != nil {
		t.Fatalf("after restore, another database may take the address: %v", err)
	}
}

func TestAddressPoolAllowsOnlyOneConcurrentIsolation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	window := testWindow(t, 31920, 31949)
	projects := make([]string, 16)
	for i := range projects {
		projects[i] = fmt.Sprintf("proj-r%02d", i)
	}
	for _, project := range projects {
		if _, err := store.AllocateDatabaseEndpointPort(ctx, project, domain.DBEndpointRolePostgres, window, testQuarantine); err != nil {
			t.Fatal(err)
		}
	}
	errs := make([]error, len(projects))
	var wg sync.WaitGroup
	for i, project := range projects {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = store.SetDatabaseAddressPool(ctx, project, domain.DBAddressPoolQuarantine)
		}()
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, storage.ErrDBAddressPoolInUse):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d databases took the quarantine address, want exactly 1", won)
	}
}

func TestAddressPoolMoveWaitsForTheQuarantineLock(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	window := testWindow(t, 31950, 31959)
	if _, err := store.AllocateDatabaseEndpointPort(ctx, "proj-lock", domain.DBEndpointRolePostgres, window, testQuarantine); err != nil {
		t.Fatal(err)
	}
	holder, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, quarantineLockKey); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- store.SetDatabaseAddressPool(ctx, "proj-lock", domain.DBAddressPoolQuarantine) }()
	select {
	case err := <-done:
		t.Fatalf("the move did not wait for the quarantine lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("after the lock was released: %v", err)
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
}

func TestAddressPoolMigrationRollsBack(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	down := mustReadMigration(t, "000164_database_endpoint_address_pool.down.sql")
	up := mustReadMigration(t, "000164_database_endpoint_address_pool.up.sql")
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
