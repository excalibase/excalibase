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
	// heldPgRestoreBody loads the archive as a throwaway login that is a member of the new database's owner and is no
	// superuser, so SQL inside the archive (a crafted object name that ends a line and runs RESET ROLE, CVE-2025-8715) can
	// never gain more than the owner has. The superuser only makes that login and drops it again: it never runs archive
	// SQL. The login lives at most three hours even if this script is killed. The load tolerates what the new database
	// already holds (a schema or extension the platform made, whose own comment the owner may not set) and a role the
	// new server does not have (a role the customer made, which a dump never carries). Any other error, or a failure
	// with no error line at all (not an archive), fails the load.
	heldPgRestoreBody = `err=$(mktemp) || exit 1; ` +
		`suffix=$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n'); login=held_restore_$suffix; ` +
		`pw=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'); ` +
		`trap 'psql -X -q -U postgres -d postgres -c "DROP ROLE IF EXISTS $login" >/dev/null 2>&1; rm -f "$err"' EXIT; ` +
		"psql -X -q -v ON_ERROR_STOP=1 -v login=$login -v pw=$pw -v owner=$owner -U postgres -d postgres >/dev/null <<'SQL' || exit 1\n" +
		heldPgLoginSQL + "SQL\n" +
		`PGPASSWORD=$pw pg_restore -h 127.0.0.1 -U "$login" "$@" 2>"$err"; rc=$?; ` +
		`if [ "$rc" -ne 0 ]; then ` +
		`if ! grep -qa 'ERROR:' "$err" || grep -a 'ERROR:' "$err" | grep -qaEv '` + heldPgTolerated + `'; then head -c 4000 "$err" >&2; exit 1; fi; fi; ` +
		`printf '%s' "$mark"`
	// heldPgTolerated matches the error lines a load may carry and still be whole.
	heldPgTolerated = `role ".*" does not exist|already exists|must be owner of (extension|schema public)`
	// heldMySQLRestoreBody reads the dump in binary mode, which turns off the client's own commands (\! and system) for
	// the batch, so no line in the file runs a shell command. Every DEFINER clause, which names the old database's login,
	// is rewritten to the new database's app login (heldMySQLDefinerSed); a data row is never touched.
	heldMySQLRestoreBody = `gzip -dc | sed -E '` + heldMySQLDefinerSed + `' | mysql --binary-mode "$@" && printf '%s' "$mark"`
)

// heldMySQLDefinerSed rewrites every DEFINER=`user`@`host` outside a data row to the new database's own app login, an
// account that exists in every database the platform builds and holds privileges in that database alone. A view,
// trigger, routine or event dumped from a database whose owner login is not on the new server then still runs.
const heldMySQLDefinerSed = "/^INSERT INTO /!s/DEFINER *= *`([^`]|``)*` *@ *`([^`]|``)*`/DEFINER=`" + provisioner.MySQLUserApp + "`@`%`/g"

// heldPgLoginSQL makes the throwaway login, which is a member of the owner and nothing more.
const heldPgLoginSQL = `CREATE ROLE :"login" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD :'pw';
GRANT :"owner" TO :"login";
SELECT format('ALTER ROLE %I VALID UNTIL %L', :'login', (now() + interval '3 hours')::text) \gexec
`

// heldPlatformSchemas are the schemas the platform builds in every database and owns itself, in the new database as in
// the old. The owner may not write them, so the load leaves what the archive holds of them out: the new database
// keeps its own (auth data and the platform's tables are not part of a restore).
var heldPlatformSchemas = []string{"auth", "excalibase", "excalibase_*"}

// heldPgRestoreCommand loads a custom-format dump into the new database, owned by its owner login.
func heldPgRestoreCommand(inst *domain.DatabaseInstance, mark string) []string {
	args := []string{"-d", inst.DatabaseName, "--no-owner", "--role=" + inst.Username}
	for _, schema := range heldPlatformSchemas {
		args = append(args, "--exclude-schema="+schema)
	}
	return heldShellCommand("sh", "", mark, []string{"owner=" + heldShellWord(inst.Username)}, args, heldPgRestoreBody)
}

// heldMySQLRestoreCommand pipes the gunzipped dump into the new database; bash gives pipefail, so a gzip that fails
// is never hidden by a mysql that succeeds.
func heldMySQLRestoreCommand(inst *domain.DatabaseInstance, mark string) []string {
	login := heldMySQLLogin(modeOf(inst))
	args := append(append([]string{}, login...), "--max-allowed-packet=1073741824", "--database="+inst.DatabaseName)
	return heldShellCommand("bash", "set -o pipefail; ", mark, []string{"logins=" + strconv.Itoa(len(login))}, args, heldMySQLRestoreBody)
}
