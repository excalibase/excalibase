package service

import (
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A held backup is loaded back by the command the format's restore names: it reads the object on stdin, loads it into
// the NEW database inst and prints the completion mark only when the load succeeded. The shell, the mark and every
// argument sit in the one script, as in the dump (held_backup_shell.go), so the engine proxy admits it unchanged.
const (
	// heldPgRestoreBody loads the archive as a throwaway login that is a member of the platform's app role (excalibase_app)
	// and no superuser, and runs it as that role (--role), so every restored object is owned by the role that owns what
	// Studio and migrations make (EXC-761): customer SQL keeps the role it always ran as, and the project's owner login gets
	// its access from the owner-access default privileges the new database already has, not from owning anything. SQL
	// inside the archive (a crafted object name that ends a line and runs RESET ROLE, CVE-2025-8715) can never gain more
	// than that role has. The superuser only makes the login and drops it again: it never runs archive SQL. The login lives
	// at most three hours even if this script is killed, its password is made inside the script and reaches the server on
	// stdin with statement logging off, never on a command line, and what it ends up owning goes to the app role before it
	// is dropped.
	//
	// The object is spooled to a file on the server's own volume first (refused up front when the volume lacks room for it
	// and a margin), so the archive's table of contents can be read and the entries the app role may not create left out
	// with -L (heldPgSkippedEntries, and extensions it may not install); the file is removed at the end. The load tolerates
	// what the new database already holds (a schema or extension the platform made, whose own comment the role may not set)
	// and a role the new server does not have (a role the customer made, which a dump never carries). A load that exits
	// non-zero must say, as pg_restore does, how many errors it ignored, and may carry no fatal line of its own (anything
	// but a statement that failed): a truncated archive or a dropped stream is never a finished load.
	//
	// The file is compressed, so it can fit where its data does not. Postgres then stops in the middle and the client only
	// sees a closed connection, so a load that failed with less than two WAL files (32 MiB) left is told as a full disk.
	heldPgRestoreBody = `dir=$(dirname "${PGDATA:-/tmp/x}"); [ -w "$dir" ] || dir=/tmp; ` +
		`need=$((size + size / 10 + 104857600)); free=$(df -Pk "$dir" | awk 'NR==2 {print $4 * 1024}'); ` +
		`[ "${free:-0}" -ge "$need" ] || { echo "` + heldNoSpaceText + `" >&2; exit 1; }; ` +
		`spool=$(mktemp -p "$dir" held-restore.XXXXXX) || exit 1; err=$(mktemp -p "$dir" held-restore.XXXXXX) || exit 1; ` +
		`list=$(mktemp -p "$dir" held-restore.XXXXXX) || exit 1; keep=$list.keep; ` +
		`suffix=$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n'); login=held_restore_$suffix; ` +
		`pw=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'); ` +
		`trap 'PGOPTIONS="` + superuserSessionOptions + `" psql -X -q -U postgres -d "$db" -c "REASSIGN OWNED BY \"$login\" TO \"$app\"; DROP OWNED BY \"$login\"" >/dev/null 2>&1; ` +
		`PGOPTIONS="` + superuserSessionOptions + `" psql -X -q -U postgres -d postgres -c "DROP ROLE IF EXISTS \"$login\"" >/dev/null 2>&1; rm -f "$spool" "$err" "$list" "$keep"' EXIT; ` +
		`cat > "$spool" || exit 1; ` +
		`PGOPTIONS="` + superuserSessionOptions + `" ` + "psql -X -q -v ON_ERROR_STOP=1 -v login=$login -v app=$app -U postgres -d postgres >/dev/null <<SQL || exit 1\n" +
		heldPgLoginSQL + "SQL\n" +
		`pg_restore -l "$spool" >"$list" 2>"$err" || { head -c 4000 "$err" >&2; exit 1; }; ` +
		`skip='` + heldPgSkippedEntries + `'; ` +
		`ext=$(PGOPTIONS="` + superuserSessionOptions + `" psql -X -At -U postgres -d "$db" -c "SELECT string_agg(name, '|') FROM pg_available_extension_versions WHERE superuser AND NOT trusted AND NOT installed"); ` +
		`[ -z "$ext" ] || skip="$skip|^[0-9]+; [0-9]+ [0-9]+ (EXTENSION - |COMMENT - EXTENSION )($ext) "; ` +
		`grep -Ev "$skip" "$list" >"$keep"; [ -s "$keep" ] || exit 1; ` +
		`PGPASSWORD=$pw pg_restore -h 127.0.0.1 -U "$login" -L "$keep" "$@" "$spool" 2>"$err"; rc=$?; ` +
		`left=$(df -Pk "${PGDATA:-$dir}" | awk 'NR==2 {print $4 * 1024}'); ` +
		`if [ "$rc" -ne 0 ]; then ` +
		`if ! grep -qa 'errors ignored on restore:' "$err" || grep -a 'pg_restore: error:' "$err" | grep -qav 'could not execute query' ` +
		`|| grep -a 'ERROR:' "$err" | grep -qaEv '` + heldPgTolerated + `'; then ` +
		`if [ "${left:-33554432}" -lt 33554432 ] || grep -qaE '` + heldPgDiskFull + `' "$err"; then echo "` + heldNoSpaceText + `" >&2; fi; head -c 4000 "$err" >&2; exit 1; fi; fi; ` +
		`printf '%s' "$mark"`
	// heldPgSkippedEntries are the archive entries a restore leaves out: they need a superuser or the owner of something
	// the platform made, and the new database has its own. They are the event triggers, the publications and what is in
	// one, the platform schemas themselves with their comments and grants, and default privileges (which are set FOR a
	// role, and only that role or a superuser may change them). The objects inside the platform schemas are left out by
	// --exclude-schema, which names each schema exactly.
	heldPgSkippedEntries = `^[0-9]+; [0-9]+ [0-9]+ (EVENT TRIGGER|PUBLICATION|DEFAULT ACL)|^[0-9]+; [0-9]+ [0-9]+ COMMENT - (EVENT TRIGGER|PUBLICATION)|` +
		`^[0-9]+; [0-9]+ [0-9]+ (SCHEMA - |(ACL|COMMENT) - SCHEMA )(auth|excalibase|excalibase_cdc|excalibase_claim) [^ ]+$`
	// heldPgDiskFull is Postgres saying the disk is full: the room of an index that failed is free again when the script
	// looks. Shared memory that ran out also says "No space left on device" and is not the disk, so the file is named.
	heldPgDiskFull = `could not extend file|could not write .*file.*No space left on device`
	// heldPgTolerated matches the error lines a load may carry and still be whole.
	heldPgTolerated = `role ".*" does not exist|already exists|must be owner of (extension|schema public)`
	// heldMySQLRestoreBody reads the dump in binary mode, which turns off the client's own commands (\! and system) for
	// the batch, so no line in the file runs a shell command. Every DEFINER clause, which names the old database's login,
	// is rewritten to the new database's admin login (heldMySQLDefinerSed); a data row is never touched.
	heldMySQLRestoreBody = `gzip -dc | sed -E '` + heldMySQLDefinerSed + `' | mysql --binary-mode "$@" && printf '%s' "$mark"`
)

// heldMySQLDefinerSed rewrites every DEFINER=`user`@`host` outside a data row to the new database's admin login, the
// customer's own login: it holds privileges in that database alone. (The app login also holds the platform database, so
// a definer routine running as it could write what the customer must never write.) A view, trigger, routine or event
// dumped from a database whose login is not on the new server then still runs, and with no more rights than its owner.
const heldMySQLDefinerSed = "/^INSERT INTO /!s/DEFINER *= *`([^`]|``)*` *@ *`([^`]|``)*`/DEFINER=`" + provisioner.MySQLUserAdmin + "`@`%`/g"

// heldNoSpaceText is what the script says when the volume cannot hold the spooled object; the restorer shows its own plain reason for it.
const heldNoSpaceText = "not enough free space on the database volume to hold the backup while it loads"

// heldPgLoginSQL makes the throwaway login, which is a member of the app role and nothing more.
const heldPgLoginSQL = `SET log_statement = 'none';
SET log_min_error_statement = 'panic';
SET log_min_duration_statement = -1;
CREATE ROLE :"login" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '$pw';
GRANT :"app" TO :"login";
SELECT format('ALTER ROLE %I VALID UNTIL %L', :'login', (now() + interval '3 hours')::text) \\gexec
`

// heldPlatformSchemas are the schemas the platform builds in every database and owns itself, in the new database as in
// the old. The owner may not write them, so the load leaves what the archive holds of them out: the new database
// keeps its own (auth data and the platform's tables are not part of a restore).
const heldCDCSchema = "excalibase_cdc"

var heldPlatformSchemas = []string{"auth", "excalibase", heldCDCSchema, "excalibase_claim"}

// heldPgRestoreCommand loads a custom-format dump of size bytes into the new database, its objects owned by the app role.
func heldPgRestoreCommand(inst *domain.DatabaseInstance, mark string, size int64) []string {
	args := []string{"-d", inst.DatabaseName, "--no-owner", "--role=" + roleApp}
	for _, schema := range heldPlatformSchemas {
		args = append(args, "--exclude-schema="+schema)
	}
	return heldShellCommand("sh", "", mark, []string{"app=" + roleApp, "db=" + heldShellWord(inst.DatabaseName), "size=" + strconv.FormatInt(max(size, 0), 10)}, args, heldPgRestoreBody)
}

// heldMySQLRestoreCommand pipes the gunzipped dump into the new database; bash gives pipefail, so a gzip that fails
// is never hidden by a mysql that succeeds.
func heldMySQLRestoreCommand(inst *domain.DatabaseInstance, mark string, _ int64) []string {
	login := heldMySQLLogin(modeOf(inst))
	args := append(append([]string{}, login...), "--max-allowed-packet=1073741824", "--database="+inst.DatabaseName)
	return heldShellCommand("bash", "set -o pipefail; ", mark, []string{"logins=" + strconv.Itoa(len(login))}, args, heldMySQLRestoreBody)
}
