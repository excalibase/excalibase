//go:build integration

package service

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371 on a real server, after the platform's registration SQL.

func helperRunnerOn(pg *rolePostgres) superuserRunner {
	return func(ctx context.Context, database, input string) (string, error) {
		exec := pg.execer()
		command := superuserPsqlCommand(database, probeServerVersionNum(ctx, exec, "app"))
		return dbscript.Psql(ctx, input, func(ctx context.Context, script string) (string, error) {
			return exec(ctx, command, script)
		})
	}
}

type helperCase struct {
	*platformSchemaCase
	ensure func() error
}

func newHelperCase(t *testing.T, image string) *helperCase {
	t.Helper()
	pg := startRolePostgresImage(t, image)
	c := newPlatformSchemaCaseOn(t, pg)
	c.register(t)
	// CloudNativePG puts pg_stat_statements into every new database.
	pg.psqlIn(t, "template1", "CREATE EXTENSION pg_stat_statements")
	run := helperRunnerOn(pg)
	return &helperCase{c, func() error { return ensureHelperDatabase(context.Background(), run, "app", customerOwner) }}
}

func (c *helperCase) mustEnsure(t *testing.T) {
	t.Helper()
	if err := c.ensure(); err != nil {
		t.Fatal(err)
	}
}

func (c *helperCase) twoAtOnce(t *testing.T) {
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = c.ensure() }()
	}
	wg.Wait()
	for _, err := range append(errs, c.ensure()) {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func (c *helperCase) emptiedByTheOwner(t *testing.T) {
	for range 2 {
		asOwner := c.pg.connectTo(t, customerOwner, customerOwnerPassword, "app_shadow")
		if _, err := asOwner.Exec("DROP SCHEMA public CASCADE; CREATE SCHEMA public"); err != nil {
			t.Fatal(err)
		}
		c.mustEnsure(t)
	}
}

func (c *helperCase) ownerAlone(t *testing.T) {
	const mayConnect = `SELECT has_database_privilege($1, 'app_shadow', 'CONNECT')`
	if !scanBool(t, c.admin, mayConnect, customerOwner) {
		t.Error("owner has no CONNECT")
	}
	for _, role := range []string{"other_role", roleApp, roleAuthAdmin} {
		if scanBool(t, c.admin, mayConnect, role) {
			t.Errorf("%s may connect", role)
		}
	}
	if scanBool(t, c.admin, `SELECT rolcreatedb FROM pg_roles WHERE rolname = $1`, customerOwner) {
		t.Error("owner got CREATEDB")
	}
}

func (c *helperCase) droppedComesBack(t *testing.T) {
	c.pg.psql(t, "DROP DATABASE app_shadow")
	c.mustEnsure(t)
	if !scanBool(t, c.admin, `SELECT EXISTS (SELECT FROM pg_database WHERE datname = 'app_shadow')`) {
		t.Fatal("not back")
	}
}

func (c *helperCase) brokenIsMadeAgain(t *testing.T) {
	c.pg.psql(t, "UPDATE pg_database SET datconnlimit = -2 WHERE datname = 'app_shadow'")
	c.mustEnsure(t)
	if !scanBool(t, c.admin, `SELECT datconnlimit = -1 FROM pg_database WHERE datname = 'app_shadow'`) {
		t.Fatal("still broken")
	}
}

func (c *helperCase) anothersIsLeftAlone(t *testing.T) {
	c.pg.psql(t, "DROP DATABASE app_shadow")
	c.pg.psql(t, "CREATE DATABASE app_shadow")
	if err := c.ensure(); err == nil || !strings.Contains(err.Error(), "taken") {
		t.Fatalf("err %v", err)
	}
	if !scanBool(t, c.admin, `SELECT datacl IS NULL FROM pg_database WHERE datname = 'app_shadow'`) {
		t.Error("its rights were changed")
	}
}

func TestHelperDatabaseOnARealServer(t *testing.T) {
	for _, image := range []string{testimages.Postgres14, testimages.Postgres17, testimages.Postgres18} {
		t.Run(image, func(t *testing.T) {
			c := newHelperCase(t, image)
			t.Run("two at once, then again", c.twoAtOnce)
			t.Run("the owner can empty it as Prisma does", c.emptiedByTheOwner)
			t.Run("the owner alone gets in and nobody may create databases", c.ownerAlone)
			t.Run("dropped by the customer it comes back", c.droppedComesBack)
			t.Run("one left broken by a crash is made again", c.brokenIsMadeAgain)
			t.Run("a database of that name with another owner is not touched", c.anothersIsLeftAlone)
		})
	}
}
