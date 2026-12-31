package provisioner

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"strings"
)

// SingleHostLogLinePrefix starts a single host's log line with its login, which is what tells the platform's
// lines from the customer's (EXC-1207). A process with no login ends the prefix at its number.
const SingleHostLogLinePrefix = "%m [%p] %q%u "

// postgresServer is the server's program.
const postgresServer = "postgres"

const logLinePrefixSetting = "log_line_prefix=" + SingleHostLogLinePrefix

// SetLogLinePrefix gives a running container made before the prefix it is now started with, by a reload, and
// reports whether it had to.
func (p *DockerPostgreSQLProvisioner) SetLogLinePrefix(ctx context.Context, containerID string) (bool, error) {
	psql := []string{"psql", "-X", "-q", "-tA", "-v", psqlStopOnError, "-U", defaultPostgresSuperuser, "-d", maintenanceConninfo, "-f", "-"}
	current, err := p.docker.ExecInContainerStdin(ctx, containerID, psql, "SELECT pg_catalog.current_setting('log_line_prefix');")
	if err != nil {
		return false, fmt.Errorf("read log_line_prefix: %w", err)
	}
	// The prefix ends in a space, so only the line break is cut.
	if strings.TrimRight(current, "\r\n") == SingleHostLogLinePrefix {
		return false, nil
	}
	apply := "ALTER SYSTEM SET log_line_prefix = " + quoteSQLString(SingleHostLogLinePrefix) + ";\nSELECT pg_reload_conf();\n"
	if _, err := dbscript.Psql(ctx, apply, p.scriptInto(containerID, psql)); err != nil {
		return false, fmt.Errorf("set log_line_prefix: %w", err)
	}
	return true, nil
}
