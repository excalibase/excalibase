package provisioner

import (
	"context"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	psqlStopOnError = "ON_ERROR_STOP=1"
	// guardDatabase is the maintenance database the settings are read and set from.
	guardDatabase = "postgres"
)

// guardSettingsSQL reads each guard setting's value and where it comes from.
// pg_catalog is named in full: the container's own superuser runs it.
const guardSettingsSQL = `SELECT name OPERATOR(pg_catalog.||) '=' OPERATOR(pg_catalog.||) setting OPERATOR(pg_catalog.||) '=' OPERATOR(pg_catalog.||) COALESCE(sourcefile, '') FROM pg_catalog.pg_settings WHERE name OPERATOR(pg_catalog.=) ANY (ARRAY['%s']) ORDER BY name;`

// SetMemoryGuard gives a running project the settings its plan names (bug 56)
// and reports whether it had to change any. A plan of 2Gi or more takes back
// Postgres's own, but only where an earlier pass wrote the setting. Every
// setting reloads, so the container is not restarted, and a setting the
// container was started with on its command line is left as it is.
func (p *DockerPostgreSQLProvisioner) SetMemoryGuard(ctx context.Context, containerID string, tier config.TierConfig) (bool, error) {
	psql := []string{"psql", "-X", "-q", "-tA", "-v", psqlStopOnError, "-U", defaultPostgresSuperuser, "-d", guardDatabase, "-f", "-"}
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
	if _, err := p.docker.ExecInContainerStdin(ctx, containerID, psql, apply); err != nil {
		return false, fmt.Errorf("set the memory guard: %w", err)
	}
	return true, nil
}
