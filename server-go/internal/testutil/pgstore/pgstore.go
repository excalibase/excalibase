//go:build integration || live

// Package pgstore provides an integration-test helper that spins up a
// throwaway Postgres container and returns a migrated *postgres.Store.
//
// It lives in its own package (rather than internal/testutil) so that the
// postgres package's own _test.go files — which import internal/testutil for
// fixture credentials — do not pull in a testutil -> postgres import cycle
// when their test binary is compiled.
package pgstore

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// New spins up a postgres:16-alpine container, runs all migrations via
// postgres.New, and returns a ready *postgres.Store. Container and store are
// torn down via t.Cleanup. Mirrors the postgres package's internal testStore
// helper so handler tests can share one Postgres harness.
func New(t *testing.T) *postgres.Store {
	t.Helper()
	store, _ := NewWithURL(t)
	return store
}

// NewWithURL is New and the connection string of the database, for a test that
// needs a second connection or a second store on it (a LISTEN, another replica).
func NewWithURL(t *testing.T) (*postgres.Store, string) {
	t.Helper()
	ctx := context.Background()

	containerPwd := testutil.FixturePassword("pg-container")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pgContainer, err := containerstart.Start(ctx, func() (*pgmod.PostgresContainer, error) {
		return pgmod.Run(ctx, testimages.Postgres16Alpine,
			pgmod.WithDatabase("platform_test"),
			pgmod.WithUsername("platform"),
			pgmod.WithPassword(containerPwd),
			pgready.Wait(),
		)
	}, terminatePostgres)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { pgContainer.Terminate(ctx) })

	host, _ := pgContainer.Host(ctx)
	port, _ := pgContainer.MappedPort(ctx, "5432/tcp")

	dsn := fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", containerPwd, host, port.Port())

	store, err := postgres.New(dsn)
	if err != nil {
		t.Fatalf("New postgres store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	// Most tests seed projects for orgs they never create.
	if err := store.RelaxOrgGuardForTests(); err != nil {
		t.Fatal(err)
	}
	return store, dsn
}

// terminatePostgres removes what a failed start left behind.
func terminatePostgres(ctx context.Context, container *pgmod.PostgresContainer) {
	if container != nil {
		_ = container.Terminate(ctx)
	}
}
