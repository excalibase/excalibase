package service

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// The role SQL runs as the superuser in a database the customer owns, and an
// owner can attach settings to that database with ALTER DATABASE: a role to
// switch to, read-only transactions, timeouts, PL/pgSQL extra errors, and —
// the nastiest — a preload library, which makes every new backend FATAL
// before it runs a line, the superuser's reconcile included. Any of them
// would leave a project on whatever grants it had (EXC-623). Client startup
// options outrank per-database settings, so the command pins every setting
// the SQL depends on, and every connect-time setting a non-superuser could
// poison.
var pinnedSessionOptions = []string{
	// A poisoned preload library FATALs the connection at startup; pinned
	// empty, the owner's value never loads. session_preload_libraries is
	// superuser-only, but we connect as the superuser, so pin it too.
	"local_preload_libraries=",
	"session_preload_libraries=",
	"role=none",
	"default_transaction_read_only=off",
	// Passwords are set by the role SQL; pin the hash so an owner's
	// password_encryption=md5 cannot weaken them, and keep CREATE off an
	// owner-chosen or invalid tablespace.
	"password_encryption=scram-sha-256",
	"default_tablespace=",
	"temp_tablespaces=",
	"statement_timeout=0",
	// Finite, never 0: a customer holding a lock on an excalibase object (or
	// a view over one) must not block the rebuild forever. On a timeout the
	// caller terminates the customer's backends and retries.
	"lock_timeout=3s",
	"idle_in_transaction_session_timeout=0",
	"idle_session_timeout=0",
	"exit_on_error=off",
	"standard_conforming_strings=on",
	"transform_null_equals=off",
	"plpgsql.extra_errors=none",
	// An owner can attach either to the database or to a role. The first would
	// hide the notices the reconcile reads to tell which script failed; the
	// second would let a column name win over a variable in the repair's PL/pgSQL.
	"client_min_messages=notice",
	"plpgsql.variable_conflict=error",
	"search_path=pg_catalog,pg_temp",
}

// transactionTimeoutMinVersion is the server_version_num of the first release
// with transaction_timeout (17.0). Naming it on an older server FATALs the
// connection, so it is pinned only when the probe reports at least this.
const transactionTimeoutMinVersion = 170000

// scramIterationsMinVersion is the server_version_num of the first release
// with scram_iterations (16.0); older servers FATAL when a client names it.
const scramIterationsMinVersion = 160000

// sessionGuardSQL starts every script: it refuses to go on unless the session
// is the superuser itself, not a role the session was switched to, in a
// writable transaction. It also turns transaction_timeout off for the
// transaction where the server has it, in case the connect-time option could
// not name it (an unknown server version).
const sessionGuardSQL = pgroles.PinnedSearchPath + `
DO $excalibase_session$
BEGIN
  PERFORM set_config('transaction_timeout', '0', true) FROM pg_settings WHERE name = 'transaction_timeout';
  IF current_user <> session_user
     OR NOT (SELECT rolsuper FROM pg_roles WHERE rolname = current_user)
     OR current_setting('transaction_read_only')::boolean THEN
    RAISE EXCEPTION 'platform role SQL must run as the superuser itself in a writable transaction'
      USING ERRCODE = 'insufficient_privilege';
  END IF;
END
$excalibase_session$;
`

// superuserPsqlCommand is psql as postgres in dbName with the session pinned and
// kept out of the server log, since role SQL names SCRAM verifiers. It reads its
// script from stdin: an exec argument lands in the exec URL, which the API
// server audits. serverVersionNum is the server_version_num the probe
// read, or 0 when it is unknown.
func superuserPsqlCommand(dbName string, serverVersionNum int) []string {
	return []string{"psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-v", "VERBOSITY=verbose", "-U", "postgres", "-d", conninfoWith(dbName, serverVersionNum, pgroles.QuietSessionOptions()), "-f", "-"}
}

// superuserScript is what superuserPsqlCommand reads. Each script is its own
// transaction, and the first failure stops the rest.
func superuserScript(scripts ...string) string {
	var input strings.Builder
	for _, script := range scripts {
		input.WriteString("BEGIN;\n" + sessionGuardSQL + script + "\nCOMMIT;\n")
	}
	input.WriteString("SELECT '" + pgroles.RoleSQLDoneMarker + "';\n")
	return input.String()
}

// serverVersionProbeCommand reads server_version_num with the connect-safe
// options, which never name a versioned setting, so it survives both an old
// server and an owner's poisoned preload library. They cannot turn off
// transaction_timeout, so it never asks in dbName, whose owner may set it
// (EXC-1400): postgres, or template1 when the project's database is postgres.
func serverVersionProbeCommand(dbName string) []string {
	asked := "postgres"
	if dbName == asked {
		asked = "template1"
	}
	return []string{"psql", "-X", "-tA", "-U", "postgres", "-d", superuserConninfo(asked, 0), "-c", "SHOW server_version_num"}
}

// roleFunctionProbeList is the role-management functions as a SQL array body.
const roleFunctionProbeList = "'" + pgroles.CreateRoleSignature + "', '" + pgroles.AlterRolePasswordSignature + "', '" + pgroles.DropRoleSignature + "'"

// authAccessProbeSQL answers t while excalibase_app can still reach anything
// in the auth schema — the schema, a relation in it, membership of auth_admin,
// or a default privilege that would hand it the next table — or can still run
// a role-management function, which only the owner's login may (EXC-761); and f
// once it cannot (EXC-628). The privilege functions count grants to PUBLIC.
//
// It also answers t while the runtime login may SET ROLE to the owner or
// excalibase_app, the roles it belongs to (a customer role it was given is its owner's business): a project upgraded from Postgres 15 keeps the memberships made there, which
// carry SET (EXC-765). set_option is read through to_jsonb because the column
// only exists from Postgres 16.
const authAccessProbeSQL = `SELECT COALESCE((CASE WHEN to_regnamespace('auth') IS NULL OR to_regrole('excalibase_app') IS NULL THEN false
ELSE pg_catalog.has_schema_privilege('excalibase_app', 'auth', 'USAGE')
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_class c
    WHERE c.relnamespace = to_regnamespace('auth') AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')
      AND pg_catalog.has_table_privilege('excalibase_app', c.oid, 'SELECT, INSERT, UPDATE, DELETE'))
  OR (to_regrole('auth_admin') IS NOT NULL AND pg_catalog.pg_has_role('excalibase_app', 'auth_admin', 'MEMBER'))
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_default_acl d, pg_catalog.aclexplode(d.defaclacl) a
    WHERE d.defaclnamespace = to_regnamespace('auth') AND a.grantee = to_regrole('excalibase_app'))
  OR EXISTS (SELECT 1 FROM unnest(ARRAY[` + roleFunctionProbeList + `]) AS f(signature)
    WHERE to_regprocedure(f.signature) IS NOT NULL
      AND pg_catalog.has_function_privilege('excalibase_app', to_regprocedure(f.signature), 'EXECUTE'))
END), false)
  OR EXISTS (SELECT 1 FROM pg_catalog.pg_auth_members m
    WHERE m.member = to_regrole('excalibase_runtime')
      AND (m.roleid = to_regrole('excalibase_app')
        OR m.roleid = (SELECT d.datdba FROM pg_catalog.pg_database d WHERE d.datname = current_database()))
      AND (SELECT r.rolcanlogin FROM pg_catalog.pg_roles r WHERE r.oid = m.member) AND coalesce((to_jsonb(m) ->> 'set_option')::boolean, false))`

// authAccessProbeCommand runs the probe as the superuser with the connect-safe
// options, so an owner's database settings cannot change its answer.
func authAccessProbeCommand(dbName string) []string {
	return []string{"psql", "-X", "-tA", "-U", "postgres", "-d", superuserConninfo(dbName, 0), "-c", authAccessProbeSQL}
}

func superuserConninfo(dbName string, serverVersionNum int) string {
	return conninfoWith(dbName, serverVersionNum, nil)
}

func conninfoWith(dbName string, serverVersionNum int, extra []string) string {
	options := make([]string, 0, len(pinnedSessionOptions)+len(extra)+2)
	for _, option := range append(append([]string{}, pinnedSessionOptions...), extra...) {
		options = append(options, "-c "+option)
	}
	if serverVersionNum >= scramIterationsMinVersion {
		// Fix the SCRAM work factor to the default so an owner cannot lower it.
		options = append(options, "-c scram_iterations=4096")
	}
	if serverVersionNum >= transactionTimeoutMinVersion {
		options = append(options, "-c transaction_timeout=0")
	}
	return "dbname=" + conninfoValue(dbName) + " options=" + conninfoValue(strings.Join(options, " "))
}

// conninfoValue quotes a libpq keyword value.
func conninfoValue(value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)
	return "'" + escaped + "'"
}

// terminateNonServiceBackendsCommand kills every client backend that is not a
// platform service — so the blocker is cleared whatever it holds: a lock on an
// excalibase object, a dependent object elsewhere, or a catalog row the second
// script needs (pg_blocking_pids could not see the last two). A customer can
// only be behind a non-service backend: customer SQL runs as excalibase_app,
// and the owner login is the owner's. Platform services (auth_admin,
// cdc_watcher, excalibase_scheduler, the DocumentDB roles, streaming_replica,
// postgres) are roles a customer can neither create nor assume, so they alone
// are spared, together with any superuser.
func terminateNonServiceBackendsCommand(dbName string) []string {
	return []string{"psql", "-X", "-U", "postgres", "-d", superuserConninfo(dbName, 0), "-c", terminateNonServiceBackendsSQL}
}

var terminateNonServiceBackendsSQL = `
SELECT pg_terminate_backend(a.pid)
FROM pg_stat_activity a
WHERE a.datname = current_database()
  AND a.pid <> pg_backend_pid()
  AND a.backend_type = 'client backend'
  AND a.usename IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM pg_roles r WHERE r.rolname = a.usename AND r.rolsuper)
  AND NOT (
    a.usename = ANY (` + serviceRoleArray() + `)
    -- A service name is the platform's only while no non-superuser holds
    -- ADMIN over it — the squat guard's own test. On 16+ an owner with
    -- CREATEROLE gets ADMIN on every role it creates, so a squatted service
    -- name is a customer's login and its backends are terminated.
    AND NOT EXISTS (
      SELECT 1 FROM pg_auth_members m
      JOIN pg_roles r ON r.oid = m.roleid
      JOIN pg_roles u ON u.oid = m.member
      WHERE r.rolname = a.usename AND m.admin_option AND NOT u.rolsuper)
  );
`

// serviceRoleArray is the SQL text[] of the platform service logins the
// terminate step must never kill. excalibase_app is NOT among them: it is the
// role customer SQL runs as, so during a rebuild a customer backend wears it.
// The owner login is not here either.
func serviceRoleArray() string {
	spared := make([]string, 0)
	for _, role := range pgroles.ReservedNames() {
		if role == roleApp || role == roleRuntime {
			continue
		}
		spared = append(spared, role)
	}
	quoted := make([]string, 0, len(spared))
	for _, role := range spared {
		quoted = append(quoted, "'"+strings.ReplaceAll(role, "'", "''")+"'")
	}
	return "ARRAY[" + strings.Join(quoted, ", ") + "]::text[]"
}

// reservedSchemaFirstSQL takes the excalibase schema back before anything a
// customer can make fail: it runs as its own transaction ahead of the squat
// guard, so a project whose registration stops still loses every write path
// its app role had into the schema and still gets the CREATE EXTENSION guard.
// A squatted platform role is reported here with a WARNING, early, but only
// the second script refuses on it: the lockdown must land regardless.
func reservedSchemaFirstSQL() string {
	return reservedSchemaRebuildSQL + reservedSchemaLockdownSQL(roleApp) + reservedSchemaGuardSQL + pgroles.SquatWarningSQL()
}

// registrationScripts are the scripts one registration or reconcile runs, each
// its own transaction, in order.
//
// The lockdown, the quarantine, the password repair and the trigger and rule
// drops commit before the registration SQL, whose guards can refuse (an owner
// can make it refuse for good by creating a platform role name), so nothing
// they do is undone or kept from running by a later step that refuses
// (EXC-821). The refusal comes last: a leftover customer object must not stop
// registration, and a failed run is re-probed for it.
func registrationScripts(roleSQL, passwordRepair string) []string {
	lockdown, quarantine, refusal := platformSchemaScripts()
	scripts := []string{reservedSchemaFirstSQL(), lockdown, quarantine}
	if passwordRepair != "" {
		scripts = append(scripts, passwordRepair)
	}
	return append(scripts, stageNotice("registration")+roleSQL, refusal)
}
