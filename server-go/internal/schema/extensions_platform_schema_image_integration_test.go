//go:build integration

package schema_test

import (
	"context"
	"database/sql"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

// EXC-1083: the superuser installs vector and postgis into a schema no
// customer role can create in, with no customer object on the search_path, and
// the customer still uses the types by their bare names.

func TestPlatformExtensionsStayAwayFromCustomerObjectsOnTheProjectImage(t *testing.T) {
	schema.RequireImageTests(t)
	for _, entry := range schema.MajorsUnderTest(t) {
		t.Run("postgres"+entry.Major, func(t *testing.T) {
			super := schema.StartImageForMajor(context.Background(), t, entry)
			router, kube, app := customerProject(t, super)
			execAll(t, super, `ALTER DATABASE postgres OWNER TO customer`)
			plantInPublic(t, super, app)
			recordSearchPaths(t, super)

			assertATakenSchemaIsRefused(t, super, app, router)
			enablePlatform(t, router)

			assertInstalledInExtensions(t, super)
			assertSearchPathsDuringInstall(t, super)
			assertPlantedNeverRan(t, super)
			assertCustomerCannotCreateInExtensions(t, super, app)
			assertBareTypesWork(t, app)
			assertNotListed(t, super, router)
			assertProbeIsCapturedOnlyInPublic(t, super, kube)
			assertChosenSearchPathIsKept(t, app, router)
		})
	}
}

func execAll(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func text(t *testing.T, db *sql.DB, query string) string {
	t.Helper()
	var value string
	if err := db.QueryRow(query).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

// plantInPublic makes, as the customer, functions and operators named like the
// ones the install scripts and their views call unqualified. Each writes who
// ran it into a side table.
func plantInPublic(t *testing.T, super, app *sql.DB) {
	t.Helper()
	execAll(t, app, `CREATE TABLE public.ran (name text, who text)`)
	body := func(name, result string) string {
		return ` LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.ran VALUES ('` + name + `', current_user); RETURN ` + result + `; END $$`
	}
	execAll(t, app,
		`CREATE FUNCTION public.upper(varchar) RETURNS text`+body("upper", "pg_catalog.upper($1::text)"),
		`CREATE FUNCTION public.replace(varchar, varchar, varchar) RETURNS text`+body("replace", "$1"),
		`CREATE FUNCTION public.split_part(varchar, varchar, integer) RETURNS text`+body("split_part", "$1"),
		`CREATE FUNCTION public.current_database(integer DEFAULT 0) RETURNS name`+body("current_database", "'x'"),
		`CREATE FUNCTION public.name_matches(name, name) RETURNS boolean`+body("operator", "false"),
		`CREATE OPERATOR public.~~ (LEFTARG = name, RIGHTARG = name, PROCEDURE = public.name_matches)`,
		`CREATE OPERATOR public.~* (LEFTARG = name, RIGHTARG = name, PROCEDURE = public.name_matches)`,
	)
	// The control: a planted function does record when it is called.
	execAll(t, app, `SELECT public.upper('x'::varchar)`)
	if got := text(t, super, `SELECT count(*)::text FROM public.ran`); got != "1" {
		t.Fatalf("the planted function recorded %s calls, want 1", got)
	}
	execAll(t, super, `TRUNCATE public.ran`)
}

// recordSearchPaths notes the search_path in effect at each DDL command, those
// inside an install script included.
func recordSearchPaths(t *testing.T, super *sql.DB) {
	t.Helper()
	execAll(t, super,
		`CREATE SCHEMA probe_log`,
		`CREATE TABLE probe_log.paths (event text, tag text, path text)`,
		`CREATE FUNCTION probe_log.note() RETURNS event_trigger LANGUAGE plpgsql SECURITY DEFINER AS $$
		 BEGIN INSERT INTO probe_log.paths VALUES (tg_event, tg_tag, pg_catalog.current_setting('search_path')); END $$`,
		`CREATE EVENT TRIGGER note_start ON ddl_command_start EXECUTE FUNCTION probe_log.note()`,
		`CREATE EVENT TRIGGER note_end ON ddl_command_end EXECUTE FUNCTION probe_log.note()`,
	)
}

func refusedAsTaken(t *testing.T, super *sql.DB, router chi.Router) {
	t.Helper()
	w := call(router, http.MethodPost, "/p1/extensions", `{"name":"vector"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "extensions") {
		t.Errorf("status %d: %s", w.Code, w.Body.String())
	}
	if got := text(t, super, `SELECT count(*)::text FROM pg_extension WHERE extname = 'vector'`); got != "0" {
		t.Errorf("vector installed although refused")
	}
}

// assertATakenSchemaIsRefused: a schema named extensions that a customer made,
// or put something in, is not installed into.
func assertATakenSchemaIsRefused(t *testing.T, super, app *sql.DB, router chi.Router) {
	t.Helper()
	execAll(t, app, `CREATE SCHEMA extensions`)
	refusedAsTaken(t, super, router)
	execAll(t, app, `DROP SCHEMA extensions`)

	// The platform's own schema that a customer was once granted CREATE on.
	execAll(t, super, `CREATE SCHEMA extensions`, `GRANT CREATE ON SCHEMA extensions TO PUBLIC, customer`)
	execAll(t, app, `CREATE FUNCTION extensions.left_behind() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	refusedAsTaken(t, super, router)
	// Emptied, it is used, and the grants go.
	execAll(t, super, `DROP FUNCTION extensions.left_behind()`)
}

func enablePlatform(t *testing.T, router chi.Router) {
	t.Helper()
	for _, name := range []string{"vector", "postgis"} {
		if w := call(router, http.MethodPost, "/p1/extensions", `{"name":"`+name+`"}`); w.Code != http.StatusCreated {
			t.Fatalf("enable %s: status %d: %s", name, w.Code, w.Body.String())
		}
	}
}

func assertInstalledInExtensions(t *testing.T, super *sql.DB) {
	t.Helper()
	got := text(t, super, `SELECT string_agg(e.extname || ' ' || n.nspname || ' ' || r.rolsuper, ', ' ORDER BY e.extname)
		FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace JOIN pg_roles r ON r.oid = e.extowner
		WHERE e.extname IN ('vector', 'postgis')`)
	if want := "postgis extensions true, vector extensions true"; got != want {
		t.Errorf("installed %q, want %q", got, want)
	}
}

func assertSearchPathsDuringInstall(t *testing.T, super *sql.DB) {
	t.Helper()
	outer := text(t, super, `SELECT string_agg(DISTINCT path, ' | ') FROM probe_log.paths
		WHERE event = 'ddl_command_start' AND tag = 'CREATE EXTENSION'`)
	if outer != "extensions, pg_catalog, pg_temp" {
		t.Errorf("CREATE EXTENSION ran with search_path %q", outer)
	}
	// Inside the scripts: what Postgres sets from the target schema.
	public := text(t, super, `SELECT count(*)::text FROM probe_log.paths
		WHERE tag IN ('CREATE FUNCTION', 'CREATE TYPE', 'CREATE VIEW', 'CREATE OPERATOR')
		  AND event = 'ddl_command_end' AND path LIKE '%public%' AND path NOT LIKE '"$user"%'`)
	if public != "0" {
		t.Errorf("%s commands of an install ran with public on the search_path", public)
	}
	execAll(t, super, `DROP EVENT TRIGGER note_start`, `DROP EVENT TRIGGER note_end`)
}

func assertPlantedNeverRan(t *testing.T, super *sql.DB) {
	t.Helper()
	// The platform reads the extension's views too.
	execAll(t, super, `SELECT * FROM extensions.geometry_columns`, `SELECT * FROM extensions.geography_columns`)
	if got := text(t, super, `SELECT COALESCE(string_agg(name || ' as ' || who, ', '), '') FROM public.ran`); got != "" {
		t.Errorf("planted code ran: %s", got)
	}
}

func assertCustomerCannotCreateInExtensions(t *testing.T, super, app *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`CREATE TABLE %s.mine (id int)`,
		`CREATE FUNCTION %s.mine() RETURNS int LANGUAGE sql AS 'SELECT 1'`,
		`CREATE TYPE %s.mine_type AS (a int)`,
	} {
		refused := strings.Replace(statement, "%s", "extensions", 1)
		if _, err := app.Exec(refused); err == nil || !strings.Contains(err.Error(), "permission denied for schema extensions") {
			t.Errorf("%s: %v", refused, err)
		}
		// The control: the same statement is the customer's to run in public.
		execAll(t, app, strings.Replace(statement, "%s", "public", 1))
	}
	got := text(t, super, `SELECT has_schema_privilege('customer', 'extensions', 'USAGE') || ' ' ||
		has_schema_privilege('customer', 'extensions', 'CREATE') || ' ' || has_schema_privilege('public', 'extensions', 'CREATE')`)
	if got != "true false false" {
		t.Errorf("usage, create, public create = %s", got)
	}
}

func assertBareTypesWork(t *testing.T, app *sql.DB) {
	t.Helper()
	if got := text(t, app, `SHOW search_path`); got != `"$user", public, extensions` {
		t.Errorf("search_path %q", got)
	}
	execAll(t, app,
		`CREATE TABLE places (v vector(3), g geometry(Point, 4326))`,
		`INSERT INTO places VALUES ('[1,2,3]', ST_SetSRID(ST_MakePoint(1, 2), 4326))`,
		`SELECT v <-> '[3,2,1]', ST_Transform(g, 3857) FROM places`,
	)
}

func assertNotListed(t *testing.T, super *sql.DB, router chi.Router) {
	t.Helper()
	for _, path := range []string{"/p1/tables", "/p1/tables?schema=extensions"} {
		w := call(router, http.MethodGet, path, "")
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "spatial_ref_sys") {
			t.Errorf("%s: status %d: %s", path, w.Code, w.Body.String())
		}
	}
	if w := call(router, http.MethodGet, "/p1/tables", ""); !strings.Contains(w.Body.String(), "places") {
		t.Errorf("the customer's table is not listed: %s", w.Body.String())
	}
	states, err := service.NewRealtimeService(super).ListTables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for _, state := range states {
		tables = append(tables, state.Schema+"."+state.Table)
	}
	if !slices.Contains(tables, "public.places") || slices.Contains(tables, "extensions.spatial_ref_sys") {
		t.Errorf("realtime tables %v", tables)
	}
}

// assertProbeIsCapturedOnlyInPublic runs the platform's own statement on a
// probe extension whose script calls a function unqualified, as an install
// script may. vector and postgis qualify theirs today; this shows the statement
// holds when one does not.
func assertProbeIsCapturedOnlyInPublic(t *testing.T, super *sql.DB, kube *containerKube) {
	t.Helper()
	installProbeExtension(t, kube.container)
	statement, ok := schema.PlatformCreateSQL("vector")
	if !ok {
		t.Fatal("no statement for vector")
	}
	run := func(script string) string {
		t.Helper()
		execAll(t, super, `TRUNCATE public.ran`)
		if out, err := kube.ExecInPodStdin(context.Background(), "", "", "", []string{"psql", "-X", "-U", "postgres", "-q", "-v", "ON_ERROR_STOP=1", "-f", "-"}, script); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		execAll(t, super, `DROP EXTENSION excalibase_probe`)
		return text(t, super, `SELECT COALESCE(string_agg(name || ' as ' || who, ', '), '') FROM public.ran`)
	}
	probe := strings.ReplaceAll(statement, "vector", "excalibase_probe")
	if got := run(probe); got != "" {
		t.Errorf("the platform's statement ran planted code: %s", got)
	}
	// The control: the same script installed into public does run it.
	if got := run(`CREATE EXTENSION excalibase_probe SCHEMA public;`); got != "upper as postgres" {
		t.Errorf("in public the probe recorded %q, want the planted upper as postgres", got)
	}
}

func installProbeExtension(t *testing.T, container string) {
	t.Helper()
	script := `set -eu
dir="$(pg_config --sharedir)/extension"
printf "default_version = '1.0'\n" > "$dir/excalibase_probe.control"
printf "SELECT upper('x'::varchar);\n" > "$dir/excalibase_probe--1.0.sql"
`
	command := exec.Command("docker", "exec", "-i", "-u", "root", container, "sh", "-s")
	command.Stdin = strings.NewReader(script)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("install the probe extension: %v: %s", err, out)
	}
}

// assertChosenSearchPathIsKept: the database owner's own search_path keeps its
// order and gains the schema once; a name that reads like SQL stays a name.
func assertChosenSearchPathIsKept(t *testing.T, app *sql.DB, router chi.Router) {
	t.Helper()
	const odd = `"x; DROP TABLE public.places; --"`
	for chosen, want := range map[string]string{
		odd + `, public`:     odd + `, public, extensions`,
		`public, extensions`: `public, extensions`,
		`''`:                 `extensions`,
	} {
		execAll(t, app, `ALTER DATABASE postgres SET search_path = `+chosen)
		enablePlatform(t, router)
		enablePlatform(t, router)
		got := text(t, app, `SHOW search_path`)
		if got != want && !(want == "extensions" && got == `"", extensions`) {
			t.Errorf("chosen %s: search_path %q, want %q", chosen, got, want)
		}
	}
	if got := text(t, app, `SELECT count(*)::text FROM public.places`); got != "1" {
		t.Errorf("places holds %s rows", got)
	}
}
