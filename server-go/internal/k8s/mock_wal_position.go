package k8s

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

// withWALPosition: a primary asked how far it has written answers with a position, whatever else it was told to say.
func withWALPosition(err error, stdin, out string) string {
	if err != nil || !strings.Contains(stdin, "pg_current_wal_lsn") {
		return out
	}
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out + "0/16B3748\n"
}

// withEndMarkers: a role script that ran prints its end marker, and a primary asked for its position answers with
// one, whatever else they were told to say.
func withEndMarkers(err error, stdin, out string) string {
	if err == nil && strings.Contains(stdin, pgroles.RoleSQLDoneMarker) {
		out += pgroles.RoleSQLDoneMarker + "\n"
	}
	return withWALPosition(err, stdin, out)
}
