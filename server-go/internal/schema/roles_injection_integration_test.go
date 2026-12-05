//go:build integration

package schema

import (
	"context"
	"database/sql"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"net/url"
	"testing"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func TestIntegration_CreateRoleStoresAHostilePasswordVerbatim(t *testing.T) {
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pg, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("testdb"),
			postgres.WithUsername("superuser"),
			postgres.WithPassword("superpass"),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = pg.Terminate(ctx) })
	host, _ := pg.Host(ctx)
	port, _ := pg.MappedPort(ctx, "5432/tcp")
	dsn := func(user, password string) string {
		u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password),
			Host: host + ":" + port.Port(), Path: "testdb", RawQuery: "sslmode=disable"}
		return u.String()
	}

	superDB, err := sql.Open("postgres", dsn("superuser", "superpass"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = superDB.Close() })
	superDB.SetMaxOpenConns(1)
	installCustomerRoleFunctions(t, superDB)
	// Role management runs as the owner's login: the functions refuse any other session (EXC-765).
	ownerDB, err := sql.Open("postgres", dsn(testOwner, "ownerpass"))
	if err != nil {
		t.Fatalf("connect as the owner: %v", err)
	}
	t.Cleanup(func() { _ = ownerDB.Close() })
	ownerDB.SetMaxOpenConns(1)
	if _, err := ownerDB.ExecContext(ctx, "SET standard_conforming_strings = off"); err != nil {
		t.Fatalf("set standard_conforming_strings: %v", err)
	}

	password := `\'; CREATE ROLE pwned SUPERUSER; -- $$ '' \\`
	if err := NewIntrospector().CreateRole(ctx, ownerDB, CreateRoleRequest{
		Name: "hostile_pw", Password: &password, Login: true,
	}); err != nil {
		t.Fatalf("CreateRole: %v", err)
	}

	var pwned int
	if err := superDB.QueryRowContext(ctx, `SELECT count(*) FROM pg_roles WHERE rolname = 'pwned'`).Scan(&pwned); err != nil {
		t.Fatalf("count: %v", err)
	}
	if pwned != 0 {
		t.Fatal("the password ran as SQL")
	}

	roleDB, err := sql.Open("postgres", dsn("hostile_pw", password))
	if err != nil {
		t.Fatalf("open as role: %v", err)
	}
	t.Cleanup(func() { _ = roleDB.Close() })
	if err := roleDB.PingContext(ctx); err != nil {
		t.Fatalf("role cannot log in with exactly the requested password: %v", err)
	}
}
