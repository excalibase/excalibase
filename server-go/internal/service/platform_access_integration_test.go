//go:build integration

package service

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1102: tables the owner creates over its own connection are the platform
// login's to read and write, as tables the platform creates are the owner's.
// EXC-1077: that holds again after the owner drops and re-creates public.

func (c *platformSchemaCase) ownerDB(t *testing.T) *sql.DB {
	t.Helper()
	return c.pg.connect(t, customerOwner, customerOwnerPassword)
}

// registerWithoutPlatformAccess is the registration as it was before the
// platform login was given the owner's tables.
func (c *platformSchemaCase) registerWithoutPlatformAccess(t *testing.T) {
	t.Helper()
	full := mustProjectRoleSQL(t, c.spec, c.creds, "cdc_watcher_pub")
	access := pgroles.PlatformAccessSQL(customerOwner)
	if !strings.Contains(full, access) {
		t.Fatal("the registration SQL does not carry the platform access SQL")
	}
	err := runSuperuserRoleSQL(context.Background(), c.pg.execer(), "app",
		registrationScripts(strings.Replace(full, access, "", 1), "")...)
	if err != nil {
		t.Fatalf("registration without platform access: %v", err)
	}
	c.connectAll(t)
}

func createOwnerTables(t *testing.T, owner *sql.DB) {
	t.Helper()
	mustExec(t, owner, `CREATE TABLE public.mine (id serial PRIMARY KEY, body text)`)
	mustExec(t, owner, `CREATE SCHEMA shop`)
	mustExec(t, owner, `CREATE TABLE shop.orders (id serial PRIMARY KEY, body text)`)
}

func expectAppUsesOwnerTables(t *testing.T, app *sql.DB) {
	t.Helper()
	for _, table := range []string{"public.mine", "shop.orders"} {
		mustExec(t, app, `INSERT INTO `+table+` (body) VALUES ('a')`)
		mustExec(t, app, `UPDATE `+table+` SET body = 'b'`)
		mustExec(t, app, `SELECT * FROM `+table)
		mustExec(t, app, `DELETE FROM `+table)
		mustExec(t, app, `TRUNCATE `+table)
		schema, name, _ := strings.Cut(table, ".")
		if !scanBool(t, app, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = $1 AND table_name = $2)`, schema, name) {
			t.Errorf("%s is not listed to excalibase_app", table)
		}
		// public is left out: registration has always granted ALL on what it holds.
		if schema != "public" && scanBool(t, app, `SELECT has_table_privilege(current_user, $1, 'TRIGGER')`, table) {
			t.Errorf("excalibase_app may put triggers on %s", table)
		}
	}
}

func TestPlatformAccess_AnOwnerTableIsVisibleToTheAppRole(t *testing.T) {
	c := newPlatformSchemaCase(t)
	c.register(t)

	createOwnerTables(t, c.ownerDB(t))

	expectAppUsesOwnerTables(t, c.app)
}

// The control: the same steps without the platform access SQL are refused.
func TestPlatformAccess_WithoutItTheOwnerTableIsHidden(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	c.registerWithoutPlatformAccess(t)

	createOwnerTables(t, c.ownerDB(t))

	mustFail(t, c.app, `SELECT * FROM public.mine`, "permission denied")
	mustFail(t, c.app, `SELECT * FROM shop.orders`, "permission denied")
}

// An existing project: the probe asks for the reconcile, and the reconcile's
// SQL shares what the owner had already created.
func TestReconcile_GivesTheAppRoleTheTablesAnOwnerAlreadyCreated(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	c.registerWithoutPlatformAccess(t)
	createOwnerTables(t, c.ownerDB(t))
	inst := &domain.DatabaseInstance{DatabaseName: "app", Username: customerOwner}
	drifted := func() bool {
		state, err := probePlatform(context.Background(), c.pg.execer(), inst)
		if err != nil {
			t.Fatalf("probe: %v", err)
		}
		return state.schemasDrifted
	}
	if !drifted() {
		t.Fatal("the probe does not ask to reconcile a project without platform access")
	}

	c.register(t)

	expectAppUsesOwnerTables(t, c.app)
	if drifted() {
		t.Fatal("the probe still asks to reconcile after the registration SQL")
	}
}

func TestPlatformAccess_AfterDropAndCreateSchemaPublicTheAppRoleCanStillCreateTables(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	c.register(t)
	owner := c.ownerDB(t)

	mustExec(t, owner, `DROP SCHEMA public CASCADE`)
	mustExec(t, owner, `CREATE SCHEMA public`)

	mustExec(t, c.app, `CREATE TABLE public.from_studio (id int)`)
	mustExec(t, owner, `CREATE TABLE public.from_psql (id int)`)
	mustExec(t, c.app, `SELECT * FROM public.from_psql`)
}

// A project whose public schema is gone still registers and gets it back.
func TestPlatformAccess_RegistrationPutsBackADroppedPublicSchema(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	c.register(t)
	owner := c.ownerDB(t)
	mustExec(t, owner, `DROP SCHEMA public CASCADE`)

	c.register(t)

	mustExec(t, c.app, `CREATE TABLE public.back (id int)`)
	mustExec(t, owner, `SELECT * FROM public.back`)
	if !scanBool(t, c.admin, `SELECT has_schema_privilege('other_role', 'public', 'USAGE')`) {
		t.Error("public lost its USAGE for every role")
	}
	mustExec(t, owner, `DROP SCHEMA public CASCADE`)
}

// Running the grants must never stop the owner's own statement.
func TestPlatformAccess_TheOwnerCanCreateASchemaForAnotherRole(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	c.register(t)
	owner := c.ownerDB(t)

	mustExec(t, owner, `CREATE ROLE helper NOLOGIN`)
	mustExec(t, owner, `GRANT helper TO `+customerOwner+` WITH SET TRUE`)

	mustExec(t, owner, `CREATE SCHEMA handed AUTHORIZATION helper`)
}

// The same on the oldest Postgres a project may run.
func TestPlatformAccess_Postgres14(t *testing.T) {
	c := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, testimages.Postgres14Alpine))
	c.register(t)

	createOwnerTables(t, c.ownerDB(t))

	expectAppUsesOwnerTables(t, c.app)
}
