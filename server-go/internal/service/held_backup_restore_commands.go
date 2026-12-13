package service

import (
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A held backup is loaded back by the command the format's restore names: it reads the object on stdin, loads it into
// the NEW database inst and prints the completion mark only when the load succeeded. The shell, the mark and every
// argument sit in the one script, as in the dump (held_backup_shell.go), so the engine proxy admits it unchanged.
const (
	// heldPgRestoreBody tolerates one thing: a statement that names a role the new server does not have (a role the
	// customer made, which a dump never carries). Any other error, or a failure with no error line at all (not an
	// archive), fails the load.
	heldPgRestoreBody = `err=$(mktemp) || exit 1; pg_restore "$@" 2>"$err"; rc=$?; ` +
		`if [ "$rc" -ne 0 ]; then ` +
		`if ! grep -qa 'ERROR:' "$err" || grep -a 'ERROR:' "$err" | grep -qav 'role ".*" does not exist'; then head -c 4000 "$err" >&2; rm -f "$err"; exit 1; fi; fi; ` +
		`rm -f "$err"; printf '%s' "$mark"`
	heldMySQLRestoreBody = `gzip -dc | mysql "$@" && printf '%s' "$mark"`
)

// heldPgRestoreCommand loads a custom-format dump into the new database as its owner. --clean --if-exists makes the
// objects the platform made in every new database (schemas, extensions) load over themselves instead of failing.
func heldPgRestoreCommand(inst *domain.DatabaseInstance, mark string) []string {
	args := []string{"-U", defaultPostgresSuperuser, "-d", inst.DatabaseName, "--no-owner", "--clean", "--if-exists"}
	if inst.Username != "" {
		args = append(args, "--role="+inst.Username)
	}
	return heldShellCommand("sh", "", mark, nil, args, heldPgRestoreBody)
}

// heldMySQLRestoreCommand pipes the gunzipped dump into the new database; bash gives pipefail, so a gzip that fails
// is never hidden by a mysql that succeeds.
func heldMySQLRestoreCommand(inst *domain.DatabaseInstance, mark string) []string {
	login := heldMySQLLogin(modeOf(inst))
	args := append(append([]string{}, login...), "--max-allowed-packet=1073741824", "--database="+inst.DatabaseName)
	return heldShellCommand("bash", "set -o pipefail; ", mark, []string{"logins=" + strconv.Itoa(len(login))}, args, heldMySQLRestoreBody)
}
