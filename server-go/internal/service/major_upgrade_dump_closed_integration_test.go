//go:build integration

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371: a database closed after the check, before a single host's upgrade fenced it, must not be left behind.
func TestTheUpgradeDumpRefusesToLeaveAClosedDatabaseOut(t *testing.T) {
	c := newHelperCase(t, testimages.Postgres16Alpine)
	dump := func() (int, string) {
		code, out, err := containerexec.Run(context.Background(), c.pg.container, []string{"sh", "-c", provisioner.DumpScript()})
		if err != nil {
			t.Fatal(err)
		}
		return code, out
	}
	c.pg.psql(t, "CREATE DATABASE archive OWNER "+customerOwner)
	c.pg.psql(t, "ALTER DATABASE archive ALLOW_CONNECTIONS false")

	if code, out := dump(); code == 0 || !strings.Contains(out, "closed to connections") {
		t.Fatalf("dumped without it: %d %s", code, out)
	}

	c.pg.psql(t, "ALTER DATABASE archive ALLOW_CONNECTIONS true")
	if code, out := dump(); code != 0 {
		t.Fatalf("dump: %d %s", code, out)
	}
}
