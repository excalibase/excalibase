//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgtemplate"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// platformTemplate is the migrated platform database every testStore copies.
var platformTemplate = pgtemplate.New(prepareTestPlatform)

// ownServerTests are the tests whose testStore must start a server of its own.
var ownServerTests sync.Map

func TestMain(m *testing.M) {
	code := m.Run()
	platformTemplate.Shutdown()
	os.Exit(code)
}

// ownServer makes testStore start a server for this test alone, for a test
// about migrations or about something the whole server shares. Call it first.
func ownServer(t *testing.T) {
	ownServerTests.Store(t, true)
	t.Cleanup(func() { ownServerTests.Delete(t) })
}

func prepareTestPlatform(dsn string) error {
	store, err := New(dsn)
	if err != nil {
		return err
	}
	// Most tests seed projects for orgs they never create.
	return errors.Join(store.RelaxOrgGuardForTests(), store.Close())
}

// testStore returns a store on a migrated database no other test can see.
func testStore(t *testing.T) *Store {
	t.Helper()
	if _, own := ownServerTests.Load(t); own {
		return ownServerStore(t)
	}
	store, err := New(platformTemplate.Database(t))
	if err != nil {
		t.Fatalf("New postgres store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// ownServerStore starts a container and migrates its empty database.
func ownServerStore(t *testing.T) *Store {
	t.Helper()
	ctx := uncheckedCtx()

	containerPwd := testutil.FixturePassword("pg-container")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pgContainer, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("platform_test"),
			postgres.WithUsername("platform"),
			postgres.WithPassword(containerPwd),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { pgContainer.Terminate(ctx) })

	host, _ := pgContainer.Host(ctx)
	port, _ := pgContainer.MappedPort(ctx, "5432/tcp")

	dsn := fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", containerPwd, host, port.Port())

	store, err := New(dsn)
	if err != nil {
		t.Fatalf("New postgres store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	// Most tests seed projects for orgs they never create.
	if err := store.RelaxOrgGuardForTests(); err != nil {
		t.Fatal(err)
	}
	return store
}
