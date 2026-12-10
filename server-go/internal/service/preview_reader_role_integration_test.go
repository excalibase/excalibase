//go:build integration

package service

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-660 on real Postgres: a preview's login reads what the reader reads, writes nothing (not even DDL in public on
// 14, with read-only turned off), is replaced by a second grant, and is gone with its sessions once revoked.

func TestPreviewReaderRoleOnPostgres14(t *testing.T) {
	previewReaderSuite(t, testimages.Postgres14Alpine)
}

func TestPreviewReaderRoleOnPostgres17(t *testing.T) {
	previewReaderSuite(t, testimages.Postgres17Alpine)
}

type previewReaderCase struct {
	pg    *rolePostgres
	owner *sql.DB
	app   *sql.DB
	admin *sql.DB
	role  string
}

func (c *previewReaderCase) grant(t *testing.T, password string) {
	t.Helper()
	verifier, err := newScramVerifier(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := runSuperuserRoleSQL(context.Background(), c.pg.execer(), "app", pgroles.PreviewReaderRoleSQL(c.role, verifier)); err != nil {
		t.Fatalf("grant: %v", err)
	}
}

func (c *previewReaderCase) revoke(t *testing.T) {
	t.Helper()
	if err := runSuperuserRoleSQL(context.Background(), c.pg.execer(), "app", pgroles.PreviewReaderRevokeSQL(c.role)); err != nil {
		t.Fatalf("revoke: %v", err)
	}
}

func previewReaderSuite(t *testing.T, image string) {
	pg := startRolePostgresImage(t, image)
	pg.psql(t, customerClusterSetupSQL())
	spec := projectRoleSpec{databaseName: "app", adminUsername: customerOwner}
	creds := projectRoleCredentials{authPassword: "Auth-Password-1", appPassword: customerAppPassword,
		watcherPassword: "Watcher-Password-1", readerPassword: readerPassword}
	if err := runSuperuserRoleSQL(context.Background(), pg.execer(), "app", reservedSchemaFirstSQL(), mustProjectRoleSQL(t, spec, creds, "cdc_watcher_pub")); err != nil {
		t.Fatalf("registration: %v", err)
	}
	role, err := pgroles.PreviewReaderRole("0b7f2c1e-9a4d-4f6b-8c3a-1d2e3f4a5b6c")
	if err != nil {
		t.Fatal(err)
	}
	c := &previewReaderCase{pg: pg, role: role,
		owner: pg.connect(t, customerOwner, customerOwnerPassword), app: pg.connect(t, roleApp, customerAppPassword), admin: pg.connect(t, "postgres", "p")}
	mustExec(t, c.app, "CREATE TABLE public.teams (id serial PRIMARY KEY, name text)")
	mustExec(t, c.app, "INSERT INTO public.teams (name) VALUES ('Leeds')")

	t.Run("reads what the reader reads, now and later", c.readsWhatTheReaderReads)
	t.Run("writes nothing and changes no schema even with read-only off", c.writesNothing)
	t.Run("holds no privileged attribute and cannot become the reader", c.isPlainAndCannotBecomeTheReader)
	t.Run("a second grant replaces the password", c.secondGrantReplacesThePassword)
	t.Run("the fence probe says no until the group lines are loaded", c.fenceProbeBeforeTheLines)
	t.Run("signs in to no other database and writes nowhere else", c.reachesNoOtherDatabase)
	t.Run("the fence probe says yes once the server loaded the group lines", c.fenceProbeAfterTheLines)
	t.Run("plain writes are refused with read-only turned off, a SECURITY DEFINER function is the limit", c.plainWritesRefusedDefinerFunctionIsTheLimit)
	t.Run("a registration after the preview exists keeps it refused DDL", c.reRegistrationKeepsDDLRefused)
	t.Run("revoking ends its sessions and drops it, and the reader stays", c.revokeDropsIt)
	t.Run("a purge after a restore drops the logins with no preview and keeps the rest", c.purgeKeepsOnlyLivePreviews)
	t.Run("a restored database's logins that own objects are locked at once and dropped from the project database", c.purgeOfARestoredDatabaseWithOwnedObjects)
}

const previewPassword = "Preview-Password-1"

func (c *previewReaderCase) readsWhatTheReaderReads(t *testing.T) {
	c.grant(t, previewPassword)
	preview := c.pg.connect(t, c.role, previewPassword)
	mustExec(t, c.owner, "CREATE TABLE public.later (id int)")
	mustExec(t, c.owner, "INSERT INTO public.later VALUES (4)")
	mustExec(t, c.app, "CREATE SCHEMA league")
	mustExec(t, c.app, "CREATE TABLE league.matches (id int)")
	mustExec(t, c.app, "INSERT INTO league.matches VALUES (3)")
	for query, want := range map[string]string{
		"SELECT name FROM public.teams":       "Leeds",
		"SELECT id::text FROM public.later":   "4",
		"SELECT id::text FROM league.matches": "3",
		"SELECT current_user":                 c.role,
		"SHOW default_transaction_read_only":  "on",
	} {
		if got := scanString(t, preview, query); got != want {
			t.Errorf("%s = %q, want %q", query, got, want)
		}
	}
	mustFail(t, preview, "SELECT * FROM auth.users", "permission denied")
	mustFail(t, preview, "SELECT * FROM excalibase.excalibase_cron_jobs", "permission denied")
}

func (c *previewReaderCase) writesNothing(t *testing.T) {
	preview := c.pg.connect(t, c.role, previewPassword)
	mustFail(t, preview, "INSERT INTO public.teams (name) VALUES ('x')", "read-only transaction")
	conn := readWriteConn(t, preview)
	for _, statement := range []string{
		"INSERT INTO public.teams (name) VALUES ('x')", "UPDATE public.later SET id = 8", "DELETE FROM league.matches",
		"TRUNCATE public.later", "SELECT nextval('teams_id_seq')", "SELECT lo_from_bytea(0, 'planted')",
	} {
		if _, err := conn.ExecContext(context.Background(), statement); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		"CREATE TABLE public.planted (id int)", "CREATE SCHEMA planted", "ALTER TABLE public.teams ADD COLUMN planted int",
		"CREATE FUNCTION public.planted() RETURNS int LANGUAGE sql AS 'SELECT 1'",
	} {
		if _, err := conn.ExecContext(context.Background(), statement); err == nil {
			t.Errorf("the preview ran %s", statement)
		}
	}
	if got := scanString(t, c.admin, "SELECT count(*)::text FROM pg_class WHERE relname = 'planted'"); got != "0" {
		t.Error("the preview left a relation behind")
	}
}

func (c *previewReaderCase) isPlainAndCannotBecomeTheReader(t *testing.T) {
	expectPlainRole(t, c.admin, c.role)
	if got := scanString(t, c.admin, "SELECT rolconnlimit::text FROM pg_roles WHERE rolname = '"+c.role+"'"); got != "5" {
		t.Errorf("connection limit %s", got)
	}
	preview := c.pg.connect(t, c.role, previewPassword)
	if scanString(t, c.admin, "SELECT current_setting('server_version_num')::int >= 160000") == "true" {
		mustFail(t, preview, "SET ROLE "+roleReader, "permission denied")
	}
}

func (c *previewReaderCase) secondGrantReplacesThePassword(t *testing.T) {
	c.grant(t, "Preview-Password-2")
	c.pg.assertLogin(t, c.role, "Preview-Password-2")
	if err := c.pg.connect(t, c.role, previewPassword).Ping(); err == nil || !strings.Contains(err.Error(), "password authentication failed") {
		t.Fatalf("the earlier password still signs in: %v", err)
	}
}

// Without the group lines in pg_hba the login, a member of the reader, signs in to postgres and template1 where no
// DDL trigger refuses it and, on Postgres 14, PUBLIC may create in public: the server's own catch-all admits it.
func (c *previewReaderCase) reachesNoOtherDatabase(t *testing.T) {
	if err := c.pg.connectDirect(t, c.role, "Preview-Password-2", "postgres").Ping(); err != nil {
		t.Fatalf("precondition: the image's own pg_hba should admit the login anywhere: %v", err)
	}
	c.pg.prependHBA(t, pgroles.ReaderHBA("host", "app"))
	if err := c.pg.connectDirect(t, c.role, "Preview-Password-2", "app").Ping(); err != nil {
		t.Fatalf("the login lost the project's database: %v", err)
	}
	for _, database := range []string{"postgres", "template1", "template0"} {
		_, err := c.pg.connectDirect(t, c.role, "Preview-Password-2", database).Exec("CREATE TABLE public.planted_elsewhere (id int)")
		if err == nil || !strings.Contains(err.Error(), "pg_hba.conf rejects") {
			t.Errorf("the login reached %s: %v", database, err)
		}
	}
	for _, database := range []string{"postgres", "template1"} {
		if got := scanString(t, c.pg.connectDirect(t, customerOwner, customerOwnerPassword, database), "SELECT count(*)::text FROM pg_class WHERE relname = 'planted_elsewhere'"); got != "0" {
			t.Errorf("%s holds what the login planted", database)
		}
	}
}

func (c *previewReaderCase) reRegistrationKeepsDDLRefused(t *testing.T) {
	spec := projectRoleSpec{databaseName: "app", adminUsername: customerOwner, resetPasswords: true}
	creds := projectRoleCredentials{authPassword: "Auth-Password-1", appPassword: customerAppPassword,
		watcherPassword: "Watcher-Password-1", readerPassword: readerPassword}
	if err := runSuperuserRoleSQL(context.Background(), c.pg.execer(), "app", reservedSchemaFirstSQL(), mustProjectRoleSQL(t, spec, creds, "cdc_watcher_pub")); err != nil {
		t.Fatalf("re-registration: %v", err)
	}
	conn := readWriteConn(t, c.pg.connect(t, c.role, "Preview-Password-2"))
	if _, err := conn.ExecContext(context.Background(), "CREATE TABLE public.planted_again (id int)"); err == nil {
		t.Fatal("the reader's own registration made the preview's DDL refusal go")
	}
}

func (c *previewReaderCase) revokeDropsIt(t *testing.T) {
	open := c.pg.connect(t, c.role, "Preview-Password-2")
	if got := scanString(t, open, "SELECT 1::text"); got != "1" {
		t.Fatal("the session did not open")
	}
	c.revoke(t)
	if _, err := open.Exec("SELECT 1"); err == nil {
		t.Error("a session the preview opened before survived the revoke")
	}
	if got := scanString(t, c.admin, "SELECT count(*)::text FROM pg_roles WHERE rolname = '"+c.role+"'"); got != "0" {
		t.Fatal("the role is still there")
	}
	if err := c.pg.connect(t, c.role, "Preview-Password-2").Ping(); err == nil {
		t.Error("the dropped login signs in")
	}
	c.revoke(t) // a role that is not there is the goal already met
	reader := c.pg.connect(t, roleReader, readerPassword)
	if got := scanString(t, reader, "SELECT name FROM public.teams"); got != "Leeds" {
		t.Errorf("the reader read %q after the preview's revoke", got)
	}
}

func (c *previewReaderCase) fenceProbe(t *testing.T) string {
	t.Helper()
	out, err := c.pg.execer()(context.Background(), readerFenceProbeCommand("app"), "")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	return strings.TrimSpace(out)
}

func (c *previewReaderCase) fenceProbeBeforeTheLines(t *testing.T) {
	if got := c.fenceProbe(t); got != "false" {
		t.Fatalf("the probe answered %q on a server whose pg_hba does not name the reader's group", got)
	}
}

// The reload that follows the file's rewrite is asynchronous: the probe answers yes only once the server loaded it.
func (c *previewReaderCase) fenceProbeAfterTheLines(t *testing.T) {
	deadline := time.Now().Add(15 * time.Second)
	for c.fenceProbe(t) != "true" {
		if time.Now().After(deadline) {
			t.Fatal("the probe never saw the loaded group lines")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// What read-only means for pull request code: grants refuse every plain write whatever the session sets, but a function
// marked SECURITY DEFINER runs with its owner's rights, which the docs and the opt-in warning say.
func (c *previewReaderCase) plainWritesRefusedDefinerFunctionIsTheLimit(t *testing.T) {
	mustExec(t, c.owner, "CREATE TABLE public.ledger (id int)")
	mustExec(t, c.owner, "CREATE FUNCTION public.add_ledger() RETURNS void LANGUAGE sql SECURITY DEFINER AS 'INSERT INTO public.ledger VALUES (1)'")
	conn := readWriteConn(t, c.pg.connect(t, c.role, "Preview-Password-2"))
	for _, statement := range []string{
		"INSERT INTO public.ledger VALUES (2)", "UPDATE public.teams SET name = 'x'", "DELETE FROM public.teams",
	} {
		if _, err := conn.ExecContext(context.Background(), statement); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("%s with read-only off: %v", statement, err)
		}
	}
	if _, err := conn.ExecContext(context.Background(), "SELECT public.add_ledger()"); err != nil {
		t.Fatalf("the documented limit no longer holds, update the docs and the warning: %v", err)
	}
	if got := scanString(t, c.admin, "SELECT count(*)::text FROM public.ledger"); got != "1" {
		t.Errorf("ledger rows %s", got)
	}
}

func (c *previewReaderCase) purgeKeepsOnlyLivePreviews(t *testing.T) {
	const keptID = "11111111-2222-4333-8444-555555555555"
	keptRole, err := pgroles.PreviewReaderRole(keptID)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{c.role, keptRole} {
		(&previewReaderCase{pg: c.pg, role: role}).grant(t, "Preview-Password-3")
	}
	open := c.pg.connect(t, c.role, "Preview-Password-3")
	if got := scanString(t, open, "SELECT 1::text"); got != "1" {
		t.Fatal("the session did not open")
	}
	purge, err := pgroles.PreviewReaderPurgeSQL([]string{keptID})
	if err != nil {
		t.Fatal(err)
	}
	if err := runSuperuserRoleSQL(context.Background(), c.pg.execer(), "app", purge); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if _, err := open.Exec("SELECT 1"); err == nil {
		t.Error("a session of a purged login survived")
	}
	if got := scanString(t, c.admin, "SELECT count(*)::text FROM pg_roles WHERE rolname = '"+c.role+"'"); got != "0" {
		t.Error("the login with no preview is still there")
	}
	if got := scanString(t, c.pg.connect(t, keptRole, "Preview-Password-3"), "SELECT name FROM public.teams"); got != "Leeds" {
		t.Errorf("the kept login read %q", got)
	}
	reader := c.pg.connect(t, roleReader, readerPassword)
	if got := scanString(t, reader, "SELECT name FROM public.teams"); got != "Leeds" {
		t.Errorf("the reader read %q after the purge", got)
	}
	none, _ := pgroles.PreviewReaderPurgeSQL(nil)
	if err := runSuperuserRoleSQL(context.Background(), c.pg.execer(), "app", none); err != nil {
		t.Fatalf("purge all: %v", err)
	}
	if got := scanString(t, c.admin, "SELECT count(*)::text FROM pg_roles WHERE rolname LIKE 'excalibase\\_preview\\_%'"); got != "0" {
		t.Errorf("%s preview logins left after a purge that keeps none", got)
	}
}

// A backup carries the objects a preview login owned (a large object needs no grant to create, and a login may be
// handed tables), and a restore recreates them in the project's database. DROP OWNED clears only the database it runs
// in, so the purge in the postgres database cannot drop such a login; the lock reaches it from anywhere.
func (c *previewReaderCase) purgeOfARestoredDatabaseWithOwnedObjects(t *testing.T) {
	const restoredID = "22222222-3333-4444-8555-666666666666"
	role, err := pgroles.PreviewReaderRole(restoredID)
	if err != nil {
		t.Fatal(err)
	}
	(&previewReaderCase{pg: c.pg, role: role}).grant(t, "Preview-Password-4")
	c.pg.psqlIn(t, "app", "CREATE TABLE public.handed (id int); ALTER TABLE public.handed OWNER TO "+role+
		"; GRANT SELECT ON public.teams TO "+role+"; SELECT lo_create(424242); ALTER LARGE OBJECT 424242 OWNER TO "+role)
	c.pg.mustRun(t, []string{"sh", "-c", "psql -U postgres -d postgres -c 'CREATE DATABASE restored' && pg_dump -U postgres -d app | psql -q -U postgres -d restored"}, "")
	c.pg.psqlIn(t, "app", "DROP OWNED BY "+role) // the source database lets go, the backup's copy does not
	open := c.pg.connect(t, role, "Preview-Password-4")
	if got := scanString(t, open, "SELECT 1::text"); got != "1" {
		t.Fatal("the session did not open")
	}
	ctx := context.Background()
	lock, err := pgroles.PreviewReaderLockSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	purge, err := pgroles.PreviewReaderPurgeSQL(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runSuperuserRoleSQL(ctx, c.pg.execer(), "postgres", lock); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if _, err := open.Exec("SELECT 1"); err == nil {
		t.Error("a session of a locked login survived")
	}
	if got := scanString(t, c.admin, "SELECT rolcanlogin::text FROM pg_roles WHERE rolname = '"+role+"'"); got != "false" {
		t.Errorf("rolcanlogin %s after the lock", got)
	}
	if err := runSuperuserRoleSQL(ctx, c.pg.execer(), "postgres", purge); err == nil {
		t.Fatal("the purge in the postgres database dropped a login that owns objects in the project's database")
	}
	if err := runSuperuserRoleSQL(ctx, c.pg.execer(), "restored", purge); err != nil {
		t.Fatalf("purge in the restored database: %v", err)
	}
	if got := scanString(t, c.admin, "SELECT count(*)::text FROM pg_roles WHERE rolname = '"+role+"'"); got != "0" {
		t.Error("the login that owned objects in the restored database is still there")
	}
}
