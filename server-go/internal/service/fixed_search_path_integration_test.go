//go:build integration

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

func ownObjectsDocker(t *testing.T) *provisioner.RealDockerClient {
	t.Helper()
	dc, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	return dc
}

// Every superuser session in the maintenance database has the fixed path,
// whatever the database is set to.
func TestOurMaintenanceSessionsHaveAFixedSearchPath(t *testing.T) {
	dc := ownObjectsDocker(t)
	pg := startRolePostgres(t)
	pg.psql(t, "ALTER DATABASE postgres SET search_path = public")
	const show = "SHOW search_path;"
	cases := map[string]struct {
		cmd   []string
		stdin string
	}{
		"write stop": {superuserScriptCommand, show},
		"sessions":   {sessionPsql, show},
		"idle pause": {clientWorkPsql, show},
		"audit":      {auditPSQL("-tA", "-c", show), ""},
	}
	for name, c := range cases {
		out, err := dc.ExecInContainerStdin(context.Background(), pg.container.GetContainerID(), c.cmd, c.stdin)
		if err != nil || strings.ReplaceAll(strings.TrimSpace(out), " ", "") != "pg_catalog,pg_temp" {
			t.Errorf("%s: search_path = %q, %v", name, strings.TrimSpace(out), err)
		}
	}
}
