// Package dbscript runs scripts fed to a database shell on stdin. psql and mysql exit 0 when their input ends early,
// so a script has succeeded only when its own last line ran and answered.
package dbscript

import (
	"context"
	"errors"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// Done is the last thing a script prints.
const Done = pgroles.RoleSQLDoneMarker

// ErrUnfinished says the shell ended without reaching the script's last line.
var ErrUnfinished = errors.New("the database script did not reach its end")

// Run feeds script to the database shell and returns what it printed.
type Run func(ctx context.Context, script string) (string, error)

// Psql runs script in psql, which must stop on its first error (ON_ERROR_STOP=1). The lone semicolon sends a
// statement the script left unterminated, so the marker cannot run ahead of it.
func Psql(ctx context.Context, script string, run Run) (string, error) {
	return finished(ctx, ended(script)+";\n\\echo "+Done+"\n", run)
}

// MySQL runs script in the mysql client without --force and with no column names. It commits at the end: the
// cluster operator's client file turns autocommit off, and rows changed without a commit are lost when the client ends.
func MySQL(ctx context.Context, script string, run Run) (string, error) {
	script = strings.TrimRight(script, " \n")
	if !strings.HasSuffix(script, ";") {
		script += ";"
	}
	return finished(ctx, script+"\nCOMMIT;\nSELECT '"+Done+"';\n", run)
}

func ended(script string) string {
	return strings.TrimRight(script, "\n") + "\n"
}

// finished returns the output before the marker; on a failed run it returns the output as it is, with the error.
func finished(ctx context.Context, script string, run Run) (string, error) {
	out, err := run(ctx, script)
	if err != nil {
		return out, err
	}
	// What the script printed last may have no line break, so the marker is looked for at the end, not on a line.
	before, found := strings.CutSuffix(strings.TrimRight(out, "\n"), Done)
	if !found {
		return "", ErrUnfinished
	}
	return before, nil
}

// Shell runs script in sh. The script's exit status stays its own.
func Shell(ctx context.Context, script string, run Run) (string, error) {
	return finished(ctx, ended(script)+"rc=$?\necho "+Done+"\nexit $rc\n", run)
}
