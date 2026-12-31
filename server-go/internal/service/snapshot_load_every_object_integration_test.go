//go:build integration

package service

import (
	"context"
	"database/sql"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// customerLookalikes are the customer's own objects with names like the
// platform's, or like the lines of pg_restore's list (EXC-1334).
var customerLookalikes = []string{
	lookalikeTables,
	`CREATE TABLE public."TABLE DATA" (id int); INSERT INTO public."TABLE DATA" VALUES (1), (2)`,
	`CREATE TABLE public."EVENT TRIGGER - excalibase_" (id int); INSERT INTO public."EVENT TRIGGER - excalibase_" VALUES (1)`,
	`CREATE TABLE public."EXTENSION - pgaudit " (id int); INSERT INTO public."EXTENSION - pgaudit " VALUES (1)`,
	`CREATE TABLE public."SCHEMA - excalibase " (id int); INSERT INTO public."SCHEMA - excalibase " VALUES (1)`,
	"CREATE TABLE public.\"line\n9; 1 1 TABLE excalibase x\" (id int); INSERT INTO public.\"line\n9; 1 1 TABLE excalibase x\" VALUES (7)",
	`CREATE TABLE public."Đơn hàng" ("số" int); INSERT INTO public."Đơn hàng" VALUES (1), (2); COMMENT ON TABLE public."Đơn hàng" IS 'chú thích'`,
	`CREATE TABLE public."with "" quote; semi" (id int); INSERT INTO public."with "" quote; semi" VALUES (1)`,
	`CREATE SCHEMA excalibasex; CREATE TABLE excalibasex.t (id int); INSERT INTO excalibasex.t VALUES (1)`,
	`CREATE SCHEMA "Excalibase"; CREATE TABLE "Excalibase".t (id int); COMMENT ON SCHEMA "Excalibase" IS 'mine'`,
	`CREATE SCHEMA excalibase_app; CREATE TABLE excalibase_app.t (id int); COMMENT ON SCHEMA excalibase_app IS 'mine'`,
	`CREATE SCHEMA "excalibase-shop"; CREATE TABLE "excalibase-shop".t (id int); INSERT INTO "excalibase-shop".t VALUES (1)`,
	// A name that is the platform's, then a space.
	`CREATE SCHEMA "excalibase stuff"; CREATE TABLE "excalibase stuff".orders (id serial PRIMARY KEY, note text);
		INSERT INTO "excalibase stuff".orders (note) SELECT 'n' FROM generate_series(1, 1000);
		CREATE INDEX orders_note ON "excalibase stuff".orders (note); COMMENT ON SCHEMA "excalibase stuff" IS 'mine'`,
	`CREATE SCHEMA "excalibase_cdc postgres"; CREATE TABLE "excalibase_cdc postgres".t (id int); INSERT INTO "excalibase_cdc postgres".t VALUES (1)`,
	`CREATE SCHEMA "DATA"; CREATE TABLE "DATA".excalibase (id int); INSERT INTO "DATA".excalibase VALUES (1)`,
	`CREATE SCHEMA extensions; CREATE TABLE extensions.t (id int); COMMENT ON SCHEMA extensions IS 'mine'`,
	`CREATE SCHEMA cdc_watcher_pub; CREATE TABLE cdc_watcher_pub.t (id int)`,
	`CREATE SCHEMA "my shop"; CREATE TABLE "my shop".items (id int PRIMARY KEY)`,
	`CREATE PUBLICATION my_pub FOR TABLE excalibasex.t; COMMENT ON PUBLICATION my_pub IS 'c'`,
	`CREATE PUBLICATION cdc_watcher_pub2 FOR TABLE excalibasex.t`,
	`CREATE PUBLICATION "cdc_watcher_pub mine" FOR TABLE excalibasex.t, "my shop".items; COMMENT ON PUBLICATION "cdc_watcher_pub mine" IS 'c'`,
	`CREATE FUNCTION public.excalibase_f(int) RETURNS int LANGUAGE sql AS 'SELECT $1'; COMMENT ON FUNCTION public.excalibase_f(int) IS 'EXTENSION vector'`,
	`CREATE SEQUENCE public.excalibase_seq; SELECT setval('public.excalibase_seq', 41)`,
	`CREATE TABLE public.ev (d date, v int) PARTITION BY RANGE (d);
		CREATE TABLE public.ev1 PARTITION OF public.ev FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
		CREATE INDEX ev_v ON public.ev (v); INSERT INTO public.ev VALUES ('2026-02-02', 1); CREATE STATISTICS public.ev_s ON d, v FROM public.ev`,
	`CREATE MATERIALIZED VIEW public.mv AS SELECT count(*) n FROM public.ev`,
	`CREATE TABLE public.par (id int PRIMARY KEY); CREATE TABLE public.chi (id serial, p int REFERENCES public.par);
		INSERT INTO public.par VALUES (1); INSERT INTO public.chi (p) VALUES (1)`,
	`CREATE TABLE public.gen (id int GENERATED ALWAYS AS IDENTITY, x numeric, y numeric GENERATED ALWAYS AS (x*2) STORED);
		INSERT INTO public.gen (x) VALUES (1.5); COMMENT ON COLUMN public.gen.x IS 'colc'`,
	`CREATE TABLE public.pg_temp_1 (id int); INSERT INTO public.pg_temp_1 VALUES (1)`,
	`CREATE DOMAIN public.pos AS int CHECK (VALUE > 0); CREATE EXTENSION hstore`,
	`CREATE TABLE public.sec (id int); INSERT INTO public.sec VALUES (1); ALTER TABLE public.sec ENABLE ROW LEVEL SECURITY;
		ALTER TABLE public.sec FORCE ROW LEVEL SECURITY; CREATE POLICY "p 1" ON public.sec AS RESTRICTIVE USING (id > 0)`,
	`SELECT lo_from_bytea(500001, 'hello'::bytea); COMMENT ON LARGE OBJECT 500001 IS 'lob'`,
	// Larger than what the download keeps of one entry.
	`DO $do$ BEGIN EXECUTE format('CREATE FUNCTION public.large() RETURNS int LANGUAGE sql AS %L', 'SELECT 1 -- ' || repeat('x', 200000)); END $do$`,
}

var inventoriedCatalogs = []string{"pg_class", "pg_proc", "pg_type", "pg_constraint", "pg_trigger", "pg_policy", "pg_rewrite",
	"pg_attrdef", "pg_namespace", "pg_extension", "pg_publication", "pg_publication_rel", "pg_publication_namespace",
	"pg_event_trigger", "pg_statistic_ext"}

// inventory is every object a database holds, its comment, and every row.
func inventory(t *testing.T, db *sql.DB) []string {
	t.Helper()
	var parts []string
	for _, c := range inventoriedCatalogs {
		parts = append(parts, `SELECT '`+c+` ' || i.type || ' ' || i.identity || ' ' || coalesce(obj_description(o.oid, '`+c+`'), '')
			FROM `+c+` o, LATERAL pg_identify_object('`+c+`'::regclass, o.oid, 0) i
			WHERE o.oid >= 16384 AND i.type <> 'toast table' AND i.identity !~ '^pg_toast|RI_ConstraintTrigger'`)
	}
	parts = append(parts,
		`SELECT 'column ' || a.attrelid::regclass || '.' || quote_ident(a.attname) || ' ' || format_type(a.atttypid, a.atttypmod) || ' ' ||
			coalesce(col_description(a.attrelid, a.attnum), '') FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
			WHERE a.attrelid >= 16384 AND a.attnum > 0 AND NOT attisdropped AND c.relkind IN ('r','p','v','m','c')`,
		`SELECT 'function ' || oid::regprocedure || md5(prosrc) FROM pg_proc WHERE oid >= 16384`,
		`SELECT 'rls ' || oid::regclass || relrowsecurity || relforcerowsecurity FROM pg_class WHERE oid >= 16384 AND relrowsecurity`,
		`SELECT 'large object ' || oid || ' ' || md5(lo_get(oid)) || coalesce(obj_description(oid, 'pg_largeobject'), '') FROM pg_largeobject_metadata`,
		`SELECT 'sequence ' || quote_ident(schemaname) || '.' || quote_ident(sequencename) || '=' || coalesce(last_value::text, 'null') FROM pg_sequences`,
		`SELECT 'rows ' || c.oid::regclass || '=' || (xpath('/row/n/text()', query_to_xml(format(
			'SELECT count(*) || md5(coalesce(string_agg(x::text, E''\n'' ORDER BY x::text), '''')) AS n FROM %I.%I x', n.nspname, c.relname),
			false, true, '')))[1]::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r','p','m') AND c.oid >= 16384 AND c.relpersistence <> 't'`) // another session's rows cannot be read
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Names come out qualified the same way on every connection.
	if _, err := conn.ExecContext(ctx, `SET search_path = pg_catalog`); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.QueryContext(ctx, strings.Join(parts, " UNION ALL "))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// A session's temporary tables are in no file, and the schemas Postgres makes for them stay when it ends. A name that
	// begins with pg_ is refused for any other schema, so nothing of a customer is left out.
	out = slices.DeleteFunc(out, regexp.MustCompile(` pg_(toast_)?temp_[0-9]+(\.| ?$)`).MatchString)
	sort.Strings(out)
	return out
}

// holdTemporaryTable keeps temporary objects open in another session until the test ends.
func holdTemporaryTable(t *testing.T, db *sql.DB) {
	t.Helper()
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(context.Background(), `CREATE TEMPORARY TABLE held (id serial PRIMARY KEY, v int DEFAULT 1 CHECK (v > 0), note text);
		INSERT INTO held (note) VALUES ('x'); ALTER TABLE held ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON held USING (true);
		CREATE TEMPORARY VIEW held_view AS SELECT id FROM held; CREATE FUNCTION pg_temp.held_f() RETURNS int LANGUAGE sql AS 'SELECT 1'`); err != nil {
		t.Fatal(err)
	}
}

func missingFrom(before, after []string) []string {
	have := map[string]int{}
	for _, line := range after {
		have[line]++
	}
	var missing []string
	for _, line := range before {
		if have[line] == 0 {
			missing = append(missing, line)
			continue
		}
		have[line]--
	}
	return missing
}

// loadEveryObject loads a new file and an older one into new projects.
func loadEveryObject(t *testing.T, image string) {
	t.Helper()
	source := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	source.register(t)
	owner := source.owner(t)
	for _, statement := range customerLookalikes {
		mustExec(t, owner, statement)
	}
	// Studio, the SQL editor, migrations and MCP all connect as the app login.
	mustExec(t, source.app, `CREATE TABLE public.excalibase_studio (id int); INSERT INTO public.excalibase_studio VALUES (1)`)
	for _, statement := range []string{
		`CREATE SCHEMA "excalibase studio"; CREATE TABLE "excalibase studio".t (id int); INSERT INTO "excalibase studio".t VALUES (1), (2)`,
		`CREATE PUBLICATION "cdc_watcher_pub studio" FOR TABLE "excalibase studio".t`,
	} {
		if result := schema.NewIntrospector().ExecuteDDL(context.Background(), source.app, statement); !result.Success {
			t.Fatalf("%s: %s", statement, result.Error)
		}
	}
	// The older file's command leaves out by owner as well as name, so none of
	// the customer's may be owned by a platform login.
	const platformOwned = `SELECT coalesce(string_agg(x, ','), '') FROM (
		SELECT nspname::text AS x FROM pg_namespace WHERE nspname LIKE ANY ('{excalibase %,excalibase\_cdc %}')
			AND pg_get_userbyid(nspowner) IN ('postgres', 'cdc_watcher')
		UNION ALL SELECT pubname::text FROM pg_publication WHERE pubname LIKE 'cdc_watcher_pub %'
			AND pg_get_userbyid(pubowner) IN ('postgres', 'cdc_watcher')) o`
	if got := scanString(t, source.admin, platformOwned); got != "" {
		t.Fatalf("made by the customer, owned by the platform: %s", got)
	}
	before := inventory(t, source.admin)
	t.Logf("%d things to copy", len(before))
	holdTemporaryTable(t, source.app)
	if with := inventory(t, source.admin); !slices.Equal(with, before) {
		t.Fatalf("a temporary table of another session is counted: %v", missingFrom(with, before))
	}
	if _, err := owner.Exec(`CREATE SCHEMA pg_temp_9`); err == nil {
		t.Fatal("a customer's schema can have a name the list leaves out")
	}
	// What the platform adds, which the load leaves to the new project.
	mustExec(t, source.admin, `SELECT excalibase.set_realtime_table('public', 'excalibase_studio', true);
		SELECT excalibase.set_realtime_table('my shop', 'items', true);
		CREATE EXTENSION IF NOT EXISTS pg_stat_statements SCHEMA public`)
	newFile, olderFile := snapshotOf(t, source.pg), source.pg.olderDump(t)

	for name, file := range map[string][]byte{"a new file": newFile, "an older file": olderFile} {
		t.Run(name, func(t *testing.T) {
			target := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
			target.register(t)
			target.pg.put(t, file, "/tmp/snapshot.dump")
			if name == "a new file" {
				target.pg.runAs(t, "pg_restore --no-owner --no-privileges -d "+ownerConnection+" /tmp/snapshot.dump")
			} else if code, output := target.pg.runShownCommand(t); code != 0 || strings.Contains(output, "error:") {
				t.Errorf("the shown command: exit %d\n%s", code, output)
			}
			if missing := missingFrom(before, inventory(t, target.admin)); len(missing) != 0 {
				t.Errorf("%d of %d lost:\n%s", len(missing), len(before), strings.Join(missing, "\n"))
			}
		})
	}
}

func TestSnapshotLoad_EveryObject_Postgres16(t *testing.T) {
	loadEveryObject(t, testimages.Postgres16Alpine)
}

func TestSnapshotLoad_EveryObject_Postgres17(t *testing.T) {
	loadEveryObject(t, testimages.Postgres17Alpine)
}
