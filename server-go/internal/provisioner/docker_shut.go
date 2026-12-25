package provisioner

import (
	"strings"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1293 on a single host: a database a restore in place rebuilds starts shut to the network.
const (
	// ShutMarkerFile, in the data directory, keeps it shut across restarts until it is removed.
	ShutMarkerFile = "excalibase.shut"
	// ShutHBAMark ends each pg_hba line that shuts it, so that opening takes out those lines only.
	ShutHBAMark = " # excalibase-restore-unmatched"
)

// ShutHBALines are the pg_hba lines that shut a rebuilt database.
func ShutHBALines() []string {
	lines := make([]string, 0, len(k8s.UnmatchedHoldLines))
	for _, line := range k8s.UnmatchedHoldLines {
		lines = append(lines, line+ShutHBAMark)
	}
	return lines
}

// shutWhileMarked is the start script's part that puts those lines first in file while the marker is there.
func shutWhileMarked(file string) string {
	return `if [ -f "$PGDATA/` + ShutMarkerFile + `" ]; then
  { printf '%s\n' '` + strings.Join(ShutHBALines(), `' '`) + `'; cat ` + file + `; } > ` + file + `.shut
  mv ` + file + `.shut ` + file + `
fi
`
}
