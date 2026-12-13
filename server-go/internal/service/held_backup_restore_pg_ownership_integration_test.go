//go:build integration

package service

import (
	"context"
	"strings"
	"testing"
)

// What the app role made in the source: a table it owns with a row, a SECURITY DEFINER function (which runs as its owner),
// a schema whose name starts like a platform one and a table in it.
const heldAppMadeObjects = `SET ROLE excalibase_app;
CREATE TABLE public.appmade (id int PRIMARY KEY, v text);
INSERT INTO public.appmade VALUES (1, 'a');
CREATE FUNCTION public.who() RETURNS text LANGUAGE sql SECURITY DEFINER AS $$ SELECT current_user::text $$;
CREATE SCHEMA "auth x";
CREATE TABLE "auth x".lookalike (id int);
INSERT INTO "auth x".lookalike VALUES (1);`

// A restore must give back what Studio and migrations would have made: objects owned by excalibase_app, not by the
// project's owner login. Owning them would hand the owner's rights to the customer's SECURITY DEFINER code and take the
// app role's own rights over its tables away.
func (r *pgRestoreRun) appObjectsStayTheAppRoles(t *testing.T) {
	for _, relation := range []string{"appmade", "kept"} {
		if got := r.query(t, "restored", "SELECT tableowner FROM pg_tables WHERE tablename = '"+relation+"'"); got != "excalibase_app" {
			t.Fatalf("%s is owned by %q", relation, got)
		}
	}
	if got := r.query(t, "restored", "SELECT pg_get_userbyid(proowner) FROM pg_proc WHERE proname = 'who'"); got != "excalibase_app" {
		t.Fatalf("the SECURITY DEFINER function is owned by %q: it would run with that role's rights", got)
	}
	if got := r.query(t, "restored", "SELECT public.who()"); got != "excalibase_app" {
		t.Fatalf("the function runs as %q", got)
	}
	r.pg.psqlIn(t, "restored", "SET ROLE excalibase_app; INSERT INTO public.appmade VALUES (2, 'b'); ALTER TABLE public.appmade ADD COLUMN extra int")
	r.pg.psqlIn(t, "restored", "SET ROLE owner_restored; SELECT count(*) FROM public.appmade")
}

func (r *pgRestoreRun) lookalikesAndUntrustedExtensions(t *testing.T) {
	if got := r.query(t, "restored", `SELECT count(*) FROM "auth x".lookalike`); got != "1" {
		t.Fatalf("a customer schema whose name starts like a platform schema was dropped: %q", got)
	}
	if got := r.query(t, "restored", "SELECT count(*) FROM pg_extension WHERE extname = 'pg_stat_statements'"); got != "0" {
		t.Fatalf("an extension the owner cannot install was created: %q", got)
	}
	if got := r.query(t, "restored", "SELECT count(*) FROM pg_extension WHERE extname = 'pg_trgm'"); got != "1" {
		t.Fatalf("an extension the owner may install is missing: %q", got)
	}
}

func (r *pgRestoreRun) refusesWithoutRoom(t *testing.T) {
	var out strings.Builder
	cmd := heldPgDumpFormat.restore(r.target, "m5", 1<<50)
	err := r.dumper.LoadDump(context.Background(), r.target, cmd, strings.NewReader("x"), &out)
	if err == nil || !strings.Contains(err.Error(), heldNoSpaceText) || out.String() != "" {
		t.Fatalf("a backup the volume cannot hold must be refused plainly: out %q err %v", out.String(), err)
	}
}
