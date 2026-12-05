//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"os"
	"path/filepath"
	"testing"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// The single-host stack runs its platform database as a role that owns the database but is no
// superuser (EXC-910), as the Kubernetes chart's platform role does. These tests run the one-shot's
// SQL, deploy/single-host/platform-db-role.sql, against a real server.

const (
	platformDatabase = "excalibase_platform"
	bootstrapRole    = "excalibase"
	platformRole     = "platform"
	// platformImage is the stack's own postgres, as deploy/single-host/compose.yaml pins it.
	platformImage = testimages.Postgres17Alpine
)

type platformServer struct {
	container testcontainers.Container
	host      string
	port      string
	bootstrap string // the bootstrap superuser's password
}

func startPlatformServer(t *testing.T) *platformServer {
	t.Helper()
	ctx := context.Background()
	password := testutil.FixturePassword("platform-bootstrap")
	if err := imagepull.EnsureLocal(ctx, platformImage); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*tcpostgres.PostgresContainer, error) {
		return tcpostgres.Run(ctx, platformImage,
			tcpostgres.WithDatabase(platformDatabase), tcpostgres.WithUsername(bootstrapRole), tcpostgres.WithPassword(password),
			pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "5432/tcp")
	return &platformServer{container: container, host: host, port: port.Port(), bootstrap: password}
}

func (s *platformServer) url(user, password string) string {
	return fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable", user, password, s.host, s.port, platformDatabase)
}

// runRoleScript applies the one-shot's SQL as the bootstrap superuser, the way its shell wrapper does.
func (s *platformServer) runRoleScript(t *testing.T, password string) {
	t.Helper()
	if err := s.applyRoleScript(password); err != nil {
		t.Fatal(err)
	}
}

// applyRoleScript is runRoleScript's body, safe to call from several goroutines.
func (s *platformServer) applyRoleScript(password string) error {
	script, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "deploy", "single-host", "platform-db-role.sql"))
	if err != nil {
		return fmt.Errorf("the role script: %w", err)
	}
	ctx := context.Background()
	if err := s.container.CopyToContainer(ctx, script, "/platform-db-role.sql", 0o644); err != nil {
		return err
	}
	command := []string{"sh", "-c", fmt.Sprintf("PGPASSWORD=%s PLATFORM_ROLE_PASSWORD=%s psql -h 127.0.0.1 -U %s -d %s -v ON_ERROR_STOP=1 -v role=%s -f /platform-db-role.sql 2>&1",
		s.bootstrap, password, bootstrapRole, platformDatabase, platformRole)}
	code, out, err := containerexec.Run(ctx, s.container, command)
	if err != nil || code != 0 {
		return fmt.Errorf("role script: exit %d, %v: %s", code, err, out)
	}
	return nil
}

func openAs(t *testing.T, url string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Ping(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	return db
}

func queryString(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	var out string
	if err := db.QueryRow(query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func requireNoSuperuserPowers(t *testing.T, db *sql.DB) {
	t.Helper()
	if got := queryString(t, db, `SELECT current_user::text || ' ' || rolsuper::text || ' ' || rolcreaterole::text || ' ' || rolcreatedb::text || ' ' || rolreplication::text || ' ' || rolbypassrls::text FROM pg_roles WHERE rolname = current_user`); got != platformRole+" false false false false false" {
		t.Fatalf("role attributes = %q", got)
	}
	if _, err := db.Exec(`CREATE ROLE intruder`); err == nil {
		t.Fatal("the platform role can create roles")
	}
	if _, err := db.Exec(`SELECT rolpassword FROM pg_authid`); err == nil {
		t.Fatal("the platform role can read password hashes")
	}
	if _, err := db.Exec(`COPY (SELECT 1) TO PROGRAM 'true'`); err == nil {
		t.Fatal("the platform role can run programs")
	}
}

// A new install: the schema is built by the platform role itself, so migrations need no superuser.
func TestPlatformRoleBuildsTheSchemaWithoutSuperuser(t *testing.T) {
	server := startPlatformServer(t)
	password := testutil.FixturePassword("platform-role")
	server.runRoleScript(t, password)

	url := server.url(platformRole, password)
	if err := Migrate(url); err != nil {
		t.Fatalf("migrate as the platform role: %v", err)
	}
	db := openAs(t, url)
	requireNoSuperuserPowers(t, db)
	if got := queryString(t, db, `SELECT count(*)::text FROM pg_tables WHERE schemaname = 'public' AND tableowner <> $1`, platformRole); got != "0" {
		t.Fatalf("%s tables are owned by someone else", got)
	}
}

// An existing install was built by the bootstrap superuser, which still owns everything. The one-shot
// hands it over, and the platform role then migrates and writes as before.
func TestPlatformRoleTakesOverAnInstallTheBootstrapSuperuserBuilt(t *testing.T) {
	server := startPlatformServer(t)
	if err := Migrate(server.url(bootstrapRole, server.bootstrap)); err != nil {
		t.Fatalf("migrate as the bootstrap superuser: %v", err)
	}
	superuser := openAs(t, server.url(bootstrapRole, server.bootstrap))
	if _, err := superuser.Exec(`CREATE TYPE legacy_mood AS ENUM ('ok'); CREATE SEQUENCE legacy_seq; CREATE VIEW legacy_view AS SELECT 1 AS one; CREATE FUNCTION legacy_fn() RETURNS int LANGUAGE sql AS 'SELECT 1'`); err != nil {
		t.Fatal(err)
	}
	if queryString(t, superuser, `SELECT count(*)::text FROM pg_tables WHERE schemaname = 'public' AND tableowner = $1`, bootstrapRole) == "0" {
		t.Fatal("the fixture has no table owned by the bootstrap superuser")
	}

	password := testutil.FixturePassword("platform-role")
	server.runRoleScript(t, password)

	url := server.url(platformRole, password)
	db := openAs(t, url)
	requireNoSuperuserPowers(t, db)
	for name, query := range map[string]string{
		"tables":    `SELECT count(*)::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND c.relkind IN ('r','p','v','m','S','f') AND c.relowner <> (SELECT oid FROM pg_roles WHERE rolname = 'platform') AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.objid = c.oid AND d.deptype IN ('a','i'))`,
		"functions": `SELECT count(*)::text FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public' AND p.proowner <> (SELECT oid FROM pg_roles WHERE rolname = 'platform')`,
		"types":     `SELECT count(*)::text FROM pg_type t JOIN pg_namespace n ON n.oid = t.typnamespace WHERE n.nspname = 'public' AND t.typtype = 'e' AND t.typowner <> (SELECT oid FROM pg_roles WHERE rolname = 'platform')`,
		"database":  `SELECT count(*)::text FROM pg_database WHERE datname = current_database() AND datdba <> (SELECT oid FROM pg_roles WHERE rolname = 'platform')`,
	} {
		if got := queryString(t, db, query); got != "0" {
			t.Errorf("%s: %s still owned by the bootstrap superuser", name, got)
		}
	}
	if err := Migrate(url); err != nil {
		t.Fatalf("migrate as the platform role over the old schema: %v", err)
	}
	if _, err := db.Exec(`ALTER VIEW legacy_view RENAME TO legacy_view2`); err != nil {
		t.Fatalf("the platform role cannot change what it took over: %v", err)
	}
}

// The one-shot runs on every start of the stack: a second run changes nothing and a new password takes.
func TestPlatformRoleScriptIsRepeatable(t *testing.T) {
	server := startPlatformServer(t)
	first := testutil.FixturePassword("platform-first")
	server.runRoleScript(t, first)
	second := testutil.FixturePassword("platform-second")
	server.runRoleScript(t, second)
	server.runRoleScript(t, second)

	openAs(t, server.url(platformRole, second))
	if db, err := sql.Open("postgres", server.url(platformRole, first)); err == nil {
		defer db.Close()
		if db.Ping() == nil {
			t.Fatal("the old password still works")
		}
	}
}

// Two provisioning pods can run the one-shot at the same moment. Without a lock around it, two
// sessions altering the same role fail with "tuple concurrently updated".
func TestPlatformRoleScriptIsSafeToRunConcurrently(t *testing.T) {
	server := startPlatformServer(t)
	password := testutil.FixturePassword("platform-concurrent")
	const runners = 8
	errs := make(chan error, runners)
	for i := 0; i < runners; i++ {
		go func() { errs <- server.applyRoleScript(password) }()
	}
	for i := 0; i < runners; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("a concurrent run failed: %v", err)
		}
	}
	openAs(t, server.url(platformRole, password))
}
