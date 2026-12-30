//go:build integration

package service

import (
	"strings"
	"testing"

	"context"

	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
)

// The list is cut at 21 names: an edge function's table must survive the cut, or the advice would be to drop.
func TestTheSQLListKeepsEdgeFunctionTablesWhenItIsCut(t *testing.T) {
	pg := startRolePostgres(t)
	pg.psql(t, `CREATE SCHEMA app; CREATE SCHEMA nosql; CREATE TABLE nosql.todos(id int);
DO $$ BEGIN FOR i IN 1..25 LOOP EXECUTE format('CREATE TABLE app.t%s(id int)', i); END LOOP; END $$;`)
	code, out, err := containerexec.Run(context.Background(), pg.container,
		[]string{"psql", "-X", "-At", "-U", "postgres", "-d", "app", "-v", "ON_ERROR_STOP=1", "-c", sqlTablesSQL})
	if err != nil || code != 0 {
		t.Fatalf("list: %d %v %s", code, err, out)
	}
	lines := strings.Fields(string(out))
	if len(lines) != maxSQLShown+1 || lines[0] != sqlTableMark+"nosql.todos" {
		t.Fatalf("listed %d, first %q", len(lines), lines)
	}
}
