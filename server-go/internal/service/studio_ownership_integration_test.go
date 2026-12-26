//go:build integration

package service

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1334: a table made over the owner's own connection is the owner's. Studio
// says why it cannot change it and why it shows no rows, and the SQL it gives
// for the rows works.

func studioRows(t *testing.T, studio *sql.DB, table string) *schema.RowsResult {
	t.Helper()
	result, err := schema.NewIntrospector().GetRows(context.Background(), studio, "public", table, schema.RowQueryOpts{})
	if err != nil {
		t.Fatalf("rows of %s: %v", table, err)
	}
	return result
}

func studioOwnershipSuite(t *testing.T, image string) {
	t.Helper()
	c := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	c.register(t)
	owner := c.owner(t)
	mustExec(t, owner, `CREATE TABLE public.notes (id int, who text); INSERT INTO public.notes VALUES (1, 'a'), (2, 'b');
		ALTER TABLE public.notes ENABLE ROW LEVEL SECURITY; CREATE POLICY mine ON public.notes USING (who = current_user);
		CREATE TABLE public.locked (id int); INSERT INTO public.locked VALUES (1), (2);
		ALTER TABLE public.locked ENABLE ROW LEVEL SECURITY;
		CREATE TABLE public.plain (id int)`)
	mustExec(t, c.app, `CREATE TABLE public.studio_rls (id int); ALTER TABLE public.studio_rls ENABLE ROW LEVEL SECURITY;
		CREATE TABLE public.studio_plain (id int)`)

	for _, table := range []string{"plain", "studio_rls", "studio_plain"} {
		if got := studioRows(t, c.app, table); got.RowPolicy != nil {
			t.Fatalf("%s is said to hide rows: %+v", table, got.RowPolicy)
		}
	}
	// The owner has a policy of their own: no SQL that would open every row past it.
	own := studioRows(t, c.app, "notes")
	if own.TotalCount != 0 || own.RowPolicy == nil || own.RowPolicy.Login != roleApp || own.RowPolicy.SQL != "" {
		t.Fatalf("notes: %d rows, row policy %+v; want the login and no SQL", own.TotalCount, own.RowPolicy)
	}

	// No policy at all: the SQL lets the app login read every row.
	const lockedRows = `SELECT count(*)::text FROM public.locked`
	if got := scanString(t, c.app, lockedRows); got != "0" {
		t.Fatalf("the app login reads %s rows before the SQL", got)
	}
	hidden := studioRows(t, c.app, "locked")
	if hidden.TotalCount != 0 || hidden.RowPolicy == nil || hidden.RowPolicy.SQL == "" {
		t.Fatalf("locked: %d rows, row policy %+v; want none and the SQL", hidden.TotalCount, hidden.RowPolicy)
	}
	mustExec(t, owner, hidden.RowPolicy.SQL)
	if got := scanString(t, c.app, lockedRows); got != "2" {
		t.Fatalf("the app login reads %s rows after the SQL", got)
	}
	if got := studioRows(t, c.app, "locked"); got.TotalCount != 2 || got.RowPolicy != nil {
		t.Fatalf("after the SQL: %d rows, row policy %+v", got.TotalCount, got.RowPolicy)
	}
	mustExec(t, owner, `DELETE FROM public.locked`)
	if got := studioRows(t, c.app, "locked"); got.RowPolicy != nil {
		t.Fatalf("an emptied table that Studio may read is said to hide rows: %+v", got.RowPolicy)
	}

	assertPartitionsUnderPolicy(t, owner, c.app)
	assertOwnerChangesExplained(t, owner, c.app)
}

// assertPartitionsUnderPolicy: a partition without a policy of its own, under a
// table with one, is offered no SQL: the owner has said who sees what.
func assertPartitionsUnderPolicy(t *testing.T, owner, studio *sql.DB) {
	t.Helper()
	mustExec(t, owner, `CREATE TABLE public.events (id int, who text) PARTITION BY LIST (id);
		CREATE TABLE public.events_1 PARTITION OF public.events FOR VALUES IN (1); INSERT INTO public.events VALUES (1, 'a');
		ALTER TABLE public.events ENABLE ROW LEVEL SECURITY; CREATE POLICY mine ON public.events USING (who = current_user);
		ALTER TABLE public.events_1 ENABLE ROW LEVEL SECURITY;
		CREATE TABLE public.logs (id int) PARTITION BY LIST (id); CREATE TABLE public.logs_1 PARTITION OF public.logs FOR VALUES IN (1);
		INSERT INTO public.logs VALUES (1); ALTER TABLE public.logs_1 ENABLE ROW LEVEL SECURITY`)
	for table, offered := range map[string]bool{"events_1": false, "logs_1": true} {
		got := studioRows(t, studio, table)
		if got.RowPolicy == nil || (got.RowPolicy.SQL != "") != offered {
			t.Fatalf("%s: row policy %+v; want SQL offered: %v", table, got.RowPolicy, offered)
		}
	}
}

// assertOwnerChangesExplained tries, as Studio, every change only an owner may
// make on what the owner made.
func assertOwnerChangesExplained(t *testing.T, owner, studio *sql.DB) {
	t.Helper()
	mustExec(t, owner, `CREATE VIEW public.v AS SELECT 1 AS one; CREATE SEQUENCE public.s; CREATE TYPE public.mood AS ENUM ('ok');
		CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS 'SELECT 1'; CREATE INDEX plain_id ON public.plain (id)`)
	for _, statement := range []string{
		`ALTER TABLE public.plain ADD COLUMN z int`, `CREATE INDEX ON public.plain (id)`, `DROP TABLE public.plain`,
		`CREATE POLICY p ON public.plain USING (true)`, `CREATE OR REPLACE VIEW public.v AS SELECT 2 AS one`,
		`ALTER SEQUENCE public.s RESTART`, `ALTER TYPE public.mood ADD VALUE 'sad'`, `DROP FUNCTION public.f()`, `DROP INDEX public.plain_id`,
	} {
		result := schema.NewIntrospector().ExecuteQuery(context.Background(), studio, statement)
		if !strings.Contains(result.Error, "must be owner of") || !strings.Contains(result.Error, "over your own database connection") {
			t.Errorf("%s: %q", statement, result.Error)
		}
		ddl := schema.NewIntrospector().ExecuteDDL(context.Background(), studio, statement)
		if ddl.Success || !strings.Contains(ddl.Error, "over your own database connection") {
			t.Errorf("DDL %s: %q", statement, ddl.Error)
		}
	}
}

func TestStudioOwnership_Postgres16(t *testing.T) {
	studioOwnershipSuite(t, testimages.Postgres16Alpine)
}

func TestStudioOwnership_Postgres17(t *testing.T) {
	studioOwnershipSuite(t, testimages.Postgres17Alpine)
}
