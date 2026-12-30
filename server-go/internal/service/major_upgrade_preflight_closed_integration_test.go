//go:build integration

package service

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371: the check as the upgrade runs it, on a real server.

func (c *helperCase) blockers(t *testing.T) []string {
	t.Helper()
	code, out, err := containerexec.Run(context.Background(), c.pg.container, []string{"sh", "-c", preflightScript()})
	if err != nil || code != 0 {
		t.Fatalf("preflight: %d %s %v", code, out, err)
	}
	findings, err := parsePreflight(out)
	if err != nil {
		t.Fatalf("parse %q: %v", out, err)
	}
	return preflightBlockers(findings, "app", "17", nil)
}

func TestPreflightOnARealServerNamesClosedDatabasesAndOpensThemAsSaid(t *testing.T) {
	c := newHelperCase(t, testimages.Postgres16Alpine)
	c.mustEnsure(t)
	c.pg.psql(t, `CREATE DATABASE "my ""old"" one" OWNER `+customerOwner)
	for _, name := range []string{`"my ""old"" one"`, "app_shadow"} {
		c.pg.psql(t, "ALTER DATABASE "+name+" ALLOW_CONNECTIONS false")
	}
	// A template of the owner's own stops pg_upgrade like any other database.
	c.pg.psql(t, `ALTER DATABASE "my ""old"" one" IS_TEMPLATE true`)

	blockers := c.blockers(t)
	if len(blockers) != 2 {
		t.Fatalf("blockers %q", blockers)
	}
	owner := c.pg.connectTo(t, customerOwner, customerOwnerPassword, "app")
	for _, blocker := range blockers {
		_, statement, found := strings.Cut(blocker, "open it with: ")
		if !found {
			t.Fatalf("no way to open it: %q", blocker)
		}
		if _, err := owner.Exec(statement); err != nil {
			t.Fatalf("the owner runs %q: %v", statement, err)
		}
	}
	if left := c.blockers(t); len(left) != 0 {
		t.Fatalf("still refused: %q", left)
	}
}

func TestPreflightOnARealServerSaysWhatTheHelperIsAndDeletesNothing(t *testing.T) {
	c := newHelperCase(t, testimages.Postgres16Alpine)
	c.mustEnsure(t)
	inHelper := c.pg.connectTo(t, customerOwner, customerOwnerPassword, "app_shadow")
	mustExec(t, inHelper, "CREATE TABLE public.left_over (id int, fn regproc)")

	blockers := c.blockers(t)

	if len(blockers) != 1 || !slices.ContainsFunc(blockers, func(b string) bool { return strings.HasSuffix(b, helperSentence) }) {
		t.Fatalf("blockers %q", blockers)
	}
	if !scanBool(t, inHelper, "SELECT to_regclass('public.left_over') IS NOT NULL") {
		t.Fatal("what was in the helper is gone")
	}
}
