//go:build integration

package schema

import (
	"context"
	"database/sql"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"io"
	"net/url"
	"strings"
	"testing"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// roleServer is a Postgres with the customer role functions, a superuser session, and the owner's session.
type roleServer struct {
	container *postgres.PostgresContainer
	superDB   *sql.DB
	ownerDB   *sql.DB
	dsn       func(user, password string) string
}

func startRoleServer(t *testing.T) roleServer {
	t.Helper()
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
	return roleServer{container: pg, superDB: superDB, ownerDB: ownerDB, dsn: dsn}
}

// signIn says whether the role gets a session with this password.
func (s roleServer) signIn(t *testing.T, role, password string) error {
	t.Helper()
	db, err := sql.Open("postgres", s.dsn(role, password))
	if err != nil {
		t.Fatalf("open as %s: %v", role, err)
	}
	defer db.Close()
	return db.PingContext(context.Background())
}

func (s roleServer) storedPassword(t *testing.T, role string) string {
	t.Helper()
	var stored sql.NullString
	if err := s.superDB.QueryRowContext(context.Background(), `SELECT rolpassword FROM pg_authid WHERE rolname = $1`, role).Scan(&stored); err != nil {
		t.Fatalf("stored password of %s: %v", role, err)
	}
	return stored.String
}

func TestIntegration_CreateRoleStoresAHostilePasswordVerbatim(t *testing.T) {
	ctx := context.Background()
	server := startRoleServer(t)
	superDB, ownerDB, dsn := server.superDB, server.ownerDB, server.dsn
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

func TestIntegration_SetRolePassword(t *testing.T) {
	ctx := context.Background()
	server := startRoleServer(t)
	for _, statement := range []string{"ALTER SYSTEM SET log_statement = 'all'", "SELECT pg_reload_conf()",
		"CREATE ROLE someone_else LOGIN PASSWORD 'theirs'"} {
		if _, err := server.superDB.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	introspector := NewIntrospector()
	before, after := "the-first-password-7c1f", "the-second-password-93ab"
	if err := introspector.CreateRole(ctx, server.ownerDB, CreateRoleRequest{Name: "Team reads", Password: &before, Login: true}); err != nil {
		t.Fatalf("CreateRole: %v", err)
	}
	if err := server.signIn(t, "Team reads", before); err != nil {
		t.Fatalf("the first password does not sign in: %v", err)
	}
	open, err := sql.Open("postgres", server.dsn("Team reads", before))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = open.Close() })
	open.SetMaxOpenConns(1)
	if err := open.PingContext(ctx); err != nil {
		t.Fatalf("open session: %v", err)
	}

	if err := introspector.SetRolePassword(ctx, server.ownerDB, "Team reads", after); err != nil {
		t.Fatalf("SetRolePassword: %v", err)
	}

	if err := server.signIn(t, "Team reads", after); err != nil {
		t.Errorf("the new password does not sign in: %v", err)
	}
	if err := server.signIn(t, "Team reads", before); err == nil {
		t.Error("the old password still signs in")
	}
	if _, err := open.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Errorf("an open connection was closed: %v", err)
	}
	assertPasswordRefused(t, server, map[string]string{
		"excalibase_app": "belongs to the platform",
		"postgres":       "belongs to the platform",
		testOwner:        "",
		"someone_else":   "is not one this project created",
		"superuser":      "is not one this project created",
		"nobody_at_all":  "is not one this project created",
	})
	assertNotInServerLog(t, server, before, after, "a-refused-password-55d0")
}

// assertPasswordRefused checks each role is refused with its sentence and keeps the password it had.
func assertPasswordRefused(t *testing.T, server roleServer, roles map[string]string) {
	t.Helper()
	for name, sentence := range roles {
		var had string
		if name != "nobody_at_all" {
			_ = server.superDB.QueryRow(`SELECT coalesce((SELECT rolpassword FROM pg_authid WHERE rolname = $1), '')`, name).Scan(&had)
		}
		err := NewIntrospector().SetRolePassword(context.Background(), server.ownerDB, name, "a-refused-password-55d0")
		if err == nil || !strings.Contains(err.Error(), sentence) {
			t.Errorf("%s: got %v, want a refusal saying %q", name, err, sentence)
		}
		var has string
		_ = server.superDB.QueryRow(`SELECT coalesce((SELECT rolpassword FROM pg_authid WHERE rolname = $1), '')`, name).Scan(&has)
		if had != has {
			t.Errorf("%s: the password changed although it was refused", name)
		}
	}
}

func assertNotInServerLog(t *testing.T, server roleServer, passwords ...string) {
	t.Helper()
	reader, err := server.container.Logs(context.Background())
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	defer reader.Close()
	logged, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read logs: %v", err)
	}
	// The control: the statement itself was logged, so a password in it would be here.
	if !strings.Contains(string(logged), "excalibase.alter_role_password") {
		t.Fatal("the server logged no password change, so this checks nothing")
	}
	for _, password := range passwords {
		if strings.Contains(string(logged), password) {
			t.Errorf("the server log holds %q", password)
		}
	}
}
