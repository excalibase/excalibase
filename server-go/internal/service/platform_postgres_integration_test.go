//go:build integration

package service

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"testing"

	tcpg "github.com/testcontainers/testcontainers-go/modules/postgres"

	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// startPlatformPostgres boots Postgres, runs the platform migrations and returns the connected store.
func startPlatformPostgres(ctx context.Context, t *testing.T) *pgstore.Store {
	t.Helper()
	pgPwd := testutil.FixturePassword("platform-int")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pgC, err := containerstart.Start(ctx, func() (*tcpg.PostgresContainer, error) {
		return tcpg.Run(ctx, testimages.Postgres16Alpine,
			tcpg.WithDatabase("platform"),
			tcpg.WithUsername("platform"),
			tcpg.WithPassword(pgPwd),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { pgC.Terminate(ctx) })

	pgHost, _ := pgC.Host(ctx)
	pgPort, _ := pgC.MappedPort(ctx, "5432/tcp")
	dsn := fmt.Sprintf("postgres://platform:%s@%s:%s/platform?sslmode=disable", pgPwd, pgHost, pgPort.Port())
	store, err := pgstore.New(dsn)
	if err != nil {
		t.Fatalf("init store: %v", err)
	}
	if err := store.RelaxOrgGuardForTests(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}
