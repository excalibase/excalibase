package provisioner

import (
	"context"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	psqlStopOnError = "ON_ERROR_STOP=1"
	// guardDatabase is the maintenance database the settings are read and set from.
	guardDatabase = "postgres"
)

// guardSettingsSQL reads each guard setting's value and where it comes from:
// the file that sets it, else what else does (command line, database, user),
// and nothing for Postgres's default.
// pg_catalog is named in full: the container's own superuser runs it.
const guardSettingsSQL = `SELECT name OPERATOR(pg_catalog.||) '=' OPERATOR(pg_catalog.||) pg_catalog.current_setting(name) OPERATOR(pg_catalog.||) '=' OPERATOR(pg_catalog.||) COALESCE(sourcefile, NULLIF(source, 'default'), '') FROM pg_catalog.pg_settings WHERE name OPERATOR(pg_catalog.=) ANY (ARRAY['%s']) ORDER BY name;`

// creationSettings are what a new container is started with that a running one
// is not given: the plan's max_connections, which Postgres reads only at start
// (bug 56), and the memory guard's settings. A plan that keeps Postgres's 100
// and has no guard needs none.
func creationSettings(tier config.TierConfig) []string {
	settings := k8s.MemoryGuardSettings(tier)
	if tier.ConnectionLimit() == config.DefaultMaxConnections && len(settings) == 0 {
		return nil
	}
	statements := []string{"max_connections = " + quoteSQLString(strconv.Itoa(tier.ConnectionLimit()))}
	for _, name := range k8s.MemoryGuardNames {
		if value, ok := settings[name]; ok {
			statements = append(statements, name+" = "+quoteSQLString(value))
		}
	}
	return statements
}

// setCreationSettings writes creationSettings into the new container's
// postgresql.auto.conf and restarts it once, so max_connections takes. Only a
// container this platform has just made is restarted: the pass over existing
// ones (SetMemoryGuard) never touches max_connections.
func (p *DockerPostgreSQLProvisioner) setCreationSettings(ctx context.Context, containerID, dbName string, tier config.TierConfig) error {
	settings := creationSettings(tier)
	if len(settings) == 0 {
		return nil
	}
	// ALTER SYSTEM refuses a transaction block: each setting gets a -c of its own.
	cmd := []string{"psql", "-U", defaultPostgresSuperuser, "-v", psqlStopOnError}
	for _, setting := range settings {
		cmd = append(cmd, "-c", "ALTER SYSTEM SET "+setting)
	}
	code, err := p.docker.ExecInContainer(ctx, containerID, cmd)
	if err != nil {
		return fmt.Errorf("set the plan's settings: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("set the plan's settings: psql exited %d", code)
	}
	if err := p.docker.StopContainer(ctx, containerID); err != nil {
		return fmt.Errorf("stop for the plan's max_connections: %w", err)
	}
	if err := p.StartHoldingPort(ctx, containerID); err != nil {
		return fmt.Errorf("start with the plan's max_connections: %w", err)
	}
	return p.waitForPostgresReady(ctx, containerID, dbName)
}

// SetMemoryGuard gives a running project the settings its plan names (bug 56)
// and reports whether it had to change any. A plan of 2Gi or more takes back
// Postgres's own, but only where an earlier pass wrote the setting. Every
// setting reloads, so the container is not restarted. A work_mem or jit that
// somebody else set, in a file, on the command line or for a database or user,
// is left as it is.
func (p *DockerPostgreSQLProvisioner) SetMemoryGuard(ctx context.Context, containerID string, tier config.TierConfig) (bool, error) {
	psql := []string{"psql", "-X", "-q", "-tA", "-v", psqlStopOnError, "-U", defaultPostgresSuperuser, "-d", maintenanceConninfo, "-f", "-"}
	read := fmt.Sprintf(guardSettingsSQL, strings.Join(k8s.MemoryGuardNames, "','"))
	current, err := p.docker.ExecInContainerStdin(ctx, containerID, psql, read)
	if err != nil {
		return false, fmt.Errorf("read the memory guard settings: %w", err)
	}
	have := map[string]struct{ value, file string }{}
	for _, line := range strings.Split(strings.TrimSpace(current), "\n") {
		if parts := strings.SplitN(strings.TrimSpace(line), "=", 3); len(parts) == 3 {
			have[parts[0]] = struct{ value, file string }{parts[1], parts[2]}
		}
	}
	want := k8s.MemoryGuardSettings(tier)
	var statements []string
	for _, name := range k8s.MemoryGuardNames {
		now, found := have[name]
		if now.file != "" && config.TenantTunableParameter(name) && !k8s.MemoryGuardWrote(name, now.value) {
			continue
		}
		switch value, named := want[name]; {
		case named && (!found || now.value != value):
			statements = append(statements, "ALTER SYSTEM SET "+name+" = "+quoteSQLString(value)+";")
		case !named && found && strings.HasSuffix(now.file, "postgresql.auto.conf"):
			statements = append(statements, "ALTER SYSTEM RESET "+name+";")
		}
	}
	if len(statements) == 0 {
		return false, nil
	}
	apply := strings.Join(statements, "\n") + "\nSELECT pg_reload_conf();\n"
	if _, err := dbscript.Psql(ctx, apply, p.scriptInto(containerID, psql)); err != nil {
		return false, fmt.Errorf("set the memory guard: %w", err)
	}
	return true, nil
}
