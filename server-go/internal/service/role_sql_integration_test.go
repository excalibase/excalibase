//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"net/url"
	"testing"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
)

var hostilePasswords = map[string][3]string{
	"dollar quote breakout": {
		"a$$; CREATE ROLE pwned_auth SUPERUSER LOGIN; DO $$ BEGIN",
		"b$$; CREATE ROLE pwned_app SUPERUSER LOGIN; DO $$ BEGIN",
		"c$$; CREATE ROLE pwned_watcher SUPERUSER LOGIN; DO $$ BEGIN",
	},
	"tagged dollar and quotes": {
		"$x$'; CREATE ROLE pwned_tag SUPERUSER; --$x$",
		`'); CREATE ROLE pwned_paren SUPERUSER; --`,
		"\"; DROP SCHEMA public CASCADE; --",
	},
	"backslashes and semicolons": {
		`\'; CREATE ROLE pwned_backslash SUPERUSER; --`,
		`\\\' ; ; \$$ \x27 E'\''`,
		"tab\tnewline\nend;",
	},
}

type rolePostgres struct {
	container testcontainers.Container
	host      string
	port      string
}

func startRolePostgres(t *testing.T) *rolePostgres {
	t.Helper()
	return startRolePostgresImage(t, testimages.Postgres16Alpine)
}

func startRolePostgresImage(t *testing.T, image string) *rolePostgres {
	t.Helper()
	pg := bootRolePostgresImage(t, image)
	t.Cleanup(func() { _ = pg.container.Terminate(context.Background()) })
	return pg
}

func bootRolePostgres(t *testing.T) *rolePostgres {
	t.Helper()
	return bootRolePostgresImage(t, testimages.Postgres16Alpine)
}

// bootRolePostgresImage starts a server the caller has to remove.
func bootRolePostgresImage(t *testing.T, image string) *rolePostgres {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, image); err != nil {
		t.Fatal(err)
	}
	pg, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, image,
			postgres.WithDatabase("app"),
			postgres.WithUsername("postgres"),
			postgres.WithPassword("p"),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	host, hostErr := pg.Host(ctx)
	port, portErr := pg.MappedPort(ctx, "5432/tcp")
	if err := errors.Join(hostErr, portErr); err != nil {
		_ = pg.Terminate(ctx)
		t.Fatalf("address of postgres: %v", err)
	}
	return &rolePostgres{container: pg, host: host, port: port.Port()}
}

// psql runs sqlText exactly the way provisioning does: psql -c as postgres.
// Multiplexed drains output first: undrained, Exec can report exit 0 before dockerd has started psql.
func (p *rolePostgres) psql(t *testing.T, sqlText string) {
	t.Helper()
	code, body, err := containerexec.Run(context.Background(), p.container,
		[]string{"psql", "-U", "postgres", "-d", "app", "-c", sqlText})
	if err != nil {
		t.Fatalf("exec psql: %v", err)
	}
	if code != 0 {
		t.Fatalf("psql exit %d: %s", code, body)
	}
}

// psqlErr runs sqlText like psql, returning a failure instead of stopping the test.
func (p *rolePostgres) psqlErr(sqlText string) error {
	code, body, err := containerexec.Run(context.Background(), p.container,
		[]string{"psql", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", sqlText})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("psql exit %d: %s", code, body)
	}
	return nil
}

func (p *rolePostgres) connect(t *testing.T, user, password string) *sql.DB {
	t.Helper()
	dsn := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     p.host + ":" + p.port,
		Path:     "app",
		RawQuery: "sslmode=disable",
	}
	db, err := sql.Open("postgres", dsn.String())
	if err != nil {
		t.Fatalf("open as %s: %v", user, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (p *rolePostgres) assertLogin(t *testing.T, role, password string) {
	t.Helper()
	var current string
	if err := p.connect(t, role, password).QueryRow("SELECT current_user").Scan(&current); err != nil {
		t.Fatalf("%s cannot log in with its password %q: %v", role, password, err)
	}
	if current != role {
		t.Fatalf("logged in as %s, want %s", current, role)
	}
}

func (p *rolePostgres) assertNoInjectedEffects(t *testing.T) {
	t.Helper()
	db := p.connect(t, "postgres", "p")
	var pwned, superusers int
	if err := db.QueryRow(`SELECT count(*) FROM pg_roles WHERE rolname LIKE 'pwned%'`).Scan(&pwned); err != nil {
		t.Fatalf("count pwned roles: %v", err)
	}
	if pwned != 0 {
		t.Fatalf("hostile password created %d role(s)", pwned)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pg_roles WHERE rolsuper`).Scan(&superusers); err != nil {
		t.Fatalf("count superusers: %v", err)
	}
	if superusers != 1 {
		t.Fatalf("superusers = %d, want only postgres", superusers)
	}
	var publicExists bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT FROM pg_namespace WHERE nspname = 'public')`).Scan(&publicExists); err != nil || !publicExists {
		t.Fatalf("public schema gone (err=%v)", err)
	}
}

func (p *rolePostgres) assertRolePasswords(t *testing.T, passwords [3]string) {
	t.Helper()
	for i, role := range []string{roleAuthAdmin, roleApp, roleWatcher} {
		p.assertLogin(t, role, passwords[i])
	}
}

func resetAll(t *testing.T, passwords [3]string) string {
	return BuildProjectRoleResetSQL(mustRoleVerifiers(t, []RolePassword{
		{Role: roleAuthAdmin, Password: passwords[0]},
		{Role: roleApp, Password: passwords[1]},
		{Role: roleWatcher, Password: passwords[2]},
	}))
}

func TestProjectRoleSQL_HostilePasswordsAreStoredVerbatimAndRunNothing(t *testing.T) {
	pg := startRolePostgres(t)

	first := hostilePasswords["dollar quote breakout"]
	pg.psql(t, BuildProjectRoleSQL(first[0], first[1], first[2], "app", "cdc_watcher_pub"))
	pg.assertNoInjectedEffects(t)
	pg.assertRolePasswords(t, first)

	for name, passwords := range hostilePasswords {
		t.Run("reset "+name, func(t *testing.T) {
			pg.psql(t, resetAll(t, passwords))
			pg.assertNoInjectedEffects(t)
			pg.assertRolePasswords(t, passwords)
		})
	}
}

func TestProjectRoleSQL_HostilePasswordsWithNonStandardStrings(t *testing.T) {
	pg := startRolePostgres(t)
	pg.psql(t, "ALTER DATABASE app SET standard_conforming_strings = off")
	pg.psql(t, "ALTER DATABASE app SET escape_string_warning = off")

	passwords := hostilePasswords["backslashes and semicolons"]
	pg.psql(t, BuildProjectRoleSQL(passwords[0], passwords[1], passwords[2], "app", "cdc_watcher_pub"))
	pg.assertNoInjectedEffects(t)
	pg.assertRolePasswords(t, passwords)

	for name, next := range hostilePasswords {
		t.Run("reset "+name, func(t *testing.T) {
			pg.psql(t, resetAll(t, next))
			pg.assertNoInjectedEffects(t)
			pg.assertRolePasswords(t, next)
		})
	}
}

func TestProjectRoleSQL_ResetAdminWithHostileName(t *testing.T) {
	pg := startRolePostgres(t)
	pg.psql(t, `CREATE ROLE "owner$$x" LOGIN PASSWORD 'old'`)
	password := fmt.Sprintf("n$$; CREATE ROLE pwned_admin SUPERUSER; --%s", `\'`)

	pg.psql(t, BuildProjectRoleResetSQL(mustRoleVerifiers(t, []RolePassword{{Role: "owner$$x", Password: password}})))

	pg.assertNoInjectedEffects(t)
	pg.assertLogin(t, "owner$$x", password)
}

// EXC-765: the runtime login's password is applied as a verifier, so a hostile
// one is stored verbatim and runs nothing, at creation and at a reset.
func TestProjectRoleSQL_RuntimeLoginTakesHostilePasswordsVerbatim(t *testing.T) {
	pg := startRolePostgres(t)
	first := hostilePasswords["dollar quote breakout"]
	pg.psql(t, `CREATE ROLE shop_owner LOGIN PASSWORD 'old'`)
	pg.psql(t, BuildProjectRoleSQL(first[0], first[1], first[2], "app", "cdc_watcher_pub"))
	pg.psql(t, pgroles.CustomerRoleSQL("shop_owner")+pgroles.OwnerAccessSQL("shop_owner"))

	for name, passwords := range hostilePasswords {
		t.Run(name, func(t *testing.T) {
			verifier, err := newScramVerifier(passwords[0])
			if err != nil {
				t.Fatal(err)
			}
			// The role is created once; a later run sets the password the platform filed.
			pg.psql(t, pgroles.RuntimeRoleSQL("shop_owner", verifier)+
				BuildProjectRoleResetSQL(mustRoleVerifiers(t, []RolePassword{{Role: roleRuntime, Password: passwords[0]}})))
			pg.assertNoInjectedEffects(t)
			pg.assertLogin(t, roleRuntime, passwords[0])
			pg.psql(t, BuildProjectRoleResetSQL(mustRoleVerifiers(t, []RolePassword{{Role: roleRuntime, Password: passwords[1]}})))
			pg.assertNoInjectedEffects(t)
			pg.assertLogin(t, roleRuntime, passwords[1])
		})
	}
}
