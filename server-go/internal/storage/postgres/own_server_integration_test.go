//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgserver"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// testStore gives each call a database of its own on the process's shared server. A test that looks at or
// changes the whole server, or runs migrations itself, says ownServer(t) and gets a container per call.

func TestMain(m *testing.M) {
	code := m.Run()
	pgserver.Shutdown()
	os.Exit(code)
}

var ownServerTests sync.Map

// ownServer is the first line of a test that needs a container per call. Such tests share nothing, so
// they run beside each other.
func ownServer(t *testing.T) {
	t.Helper()
	t.Parallel()
	ownServerTests.Store(t.Name(), true)
	t.Cleanup(func() { ownServerTests.Delete(t.Name()) })
}

func testDatabase(t *testing.T) string {
	t.Helper()
	top, _, _ := strings.Cut(t.Name(), "/")
	if _, own := ownServerTests.Load(top); own {
		return ownServerDatabase(t)
	}
	return pgserver.Database(t, "platform", Migrate)
}

// relaxedDatabase is testDatabase without the org guard: most tests seed projects for orgs they never create.
func relaxedDatabase(t *testing.T) string {
	t.Helper()
	top, _, _ := strings.Cut(t.Name(), "/")
	if _, own := ownServerTests.Load(top); !own {
		return pgserver.Database(t, "relaxed", migrateRelaxed)
	}
	dsn := ownServerDatabase(t)
	if err := migrateRelaxed(dsn); err != nil {
		t.Fatal(err)
	}
	return dsn
}

func migrateRelaxed(dsn string) error {
	store, err := New(dsn)
	if err != nil {
		return err
	}
	return errors.Join(store.RelaxOrgGuardForTests(), store.CloseForTests())
}

func ownServerDatabase(t *testing.T) string {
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
			testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql/data": ""}),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { pgContainer.Terminate(ctx) })

	host, _ := pgContainer.Host(ctx)
	port, _ := pgContainer.MappedPort(ctx, "5432/tcp")

	return fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", containerPwd, host, port.Port())
}
