//go:build integration

package service

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// containerDumpClient runs the export's own pg_dump in a container, through a
// pipe as a pod exec does.
type containerDumpClient struct {
	*k8s.MockClient
	pg *rolePostgres
}

func (c containerDumpClient) StreamExecInPod(ctx context.Context, _, _, _ string, cmd []string, _ io.Reader, out io.Writer) error {
	script := strings.Join(quoteArgs(cmd), " ") + " | cat > /tmp/stream.dump"
	if _, err := c.pg.execOutput(ctx, []string{"bash", "-o", "pipefail", "-c", script}); err != nil {
		return err
	}
	file, err := c.pg.container.CopyFileFromContainer(ctx, "/tmp/stream.dump")
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(out, file)
	return err
}

// snapshotOf is the file the platform's snapshot download gives for pg.
func snapshotOf(t *testing.T, pg *rolePostgres) []byte {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "load", Namespace: "ns", Status: "ACTIVE", DatabaseName: "app"}); err != nil {
		t.Fatal(err)
	}
	export, err := NewSnapshotService(store, containerDumpClient{k8s.NewMockClient(), pg}).
		PrepareSnapshot(context.Background(), "load", domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := export.WriteTo(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func (p *rolePostgres) put(t *testing.T, data []byte, path string) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(local, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.container.CopyFileToContainer(context.Background(), local, path, 0o644); err != nil {
		t.Fatal(err)
	}
}

// runAs runs a shell command in the container as the owner's own connection.
func (p *rolePostgres) runAs(t *testing.T, command string) {
	t.Helper()
	code, body, err := containerexec.Run(context.Background(), p.container, []string{"sh", "-c",
		"PGPASSWORD='" + customerOwnerPassword + "' " + command + " 2>&1"})
	if err != nil || code != 0 || strings.Contains(body, "error:") {
		t.Fatalf("%s: exit %d, %v\n%s", command, code, err, body)
	}
}

const ownerConnection = "postgresql://" + customerOwner + "@127.0.0.1:5432/app"

// seedBothLogins makes what a customer makes, over their own connection and in
// Studio, and what the platform adds on top.
func seedBothLogins(t *testing.T, c *platformSchemaCase) {
	t.Helper()
	owner := c.owner(t)
	mustExec(t, c.app, `CREATE SCHEMA shop; CREATE TYPE shop.state AS ENUM ('new','paid');
		CREATE TABLE shop.orders (id serial PRIMARY KEY, s shop.state DEFAULT 'new', note text);
		CREATE VIEW shop.paid AS SELECT * FROM shop.orders WHERE s = 'paid';
		CREATE FUNCTION shop.stamp() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.note := 'stamped'; RETURN NEW; END $$;
		CREATE TRIGGER stamp BEFORE INSERT ON shop.orders FOR EACH ROW EXECUTE FUNCTION shop.stamp();
		INSERT INTO shop.orders (s) VALUES ('paid'), ('new');
		CREATE TABLE public.books (id serial PRIMARY KEY, title text);
		INSERT INTO public.books (title) SELECT 'b' FROM generate_series(1, 5);
		CREATE SEQUENCE public.counter START 100`)
	mustExec(t, owner, `CREATE EXTENSION pgcrypto; CREATE SCHEMA tools;
		CREATE TABLE tools.jobs (id uuid PRIMARY KEY DEFAULT gen_random_uuid()); INSERT INTO tools.jobs DEFAULT VALUES;
		CREATE TABLE public.notes (id int, who text); INSERT INTO public.notes VALUES (1, 'a'), (2, 'b');
		ALTER TABLE public.notes ENABLE ROW LEVEL SECURITY;
		CREATE POLICY mine ON public.notes USING (who = current_user);
		CREATE PUBLICATION my_pub FOR TABLE tools.jobs`)
	mustExec(t, c.admin, `SELECT excalibase.set_realtime_table('public', 'books', true);
		CREATE EXTENSION IF NOT EXISTS pg_stat_statements SCHEMA public`)
}

const loadedCounts = `SELECT (SELECT count(*) FROM public.books) || ' ' || (SELECT count(*) FROM shop.orders) || ' ' ||
	(SELECT count(*) FROM shop.paid) || ' ' || (SELECT count(*) FROM tools.jobs) || ' ' || nextval('public.counter')`

func assertCustomerObjects(t *testing.T, pg *rolePostgres) {
	t.Helper()
	admin := pg.connect(t, "postgres", "p")
	if got := scanString(t, admin, `SELECT string_agg(x, ',' ORDER BY x) FROM (
		SELECT 'ext ' || extname AS x FROM pg_extension WHERE extname = 'pgcrypto'
		UNION ALL SELECT 'pub ' || pubname || ' ' || tablename FROM pg_publication_tables WHERE pubname = 'my_pub'
		UNION ALL SELECT 'trigger ' || tgname FROM pg_trigger WHERE tgname = 'stamp'
		UNION ALL SELECT 'policy ' || polname FROM pg_policy) o`); got != "ext pgcrypto,policy mine,pub my_pub jobs,trigger stamp" {
		t.Fatalf("customer objects after the load: %q", got)
	}
}

func loadIntoNewProject(t *testing.T, sourceImage, targetImage string) {
	t.Helper()
	source := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, sourceImage))
	source.register(t)
	seedBothLogins(t, source)
	mustExec(t, source.owner(t), lookalikeTables)
	mustExec(t, source.app, `CREATE FUNCTION shop.secret() RETURNS int LANGUAGE sql AS 'SELECT 1';
		REVOKE EXECUTE ON FUNCTION shop.secret() FROM PUBLIC`)
	const anyoneRuns = `SELECT has_function_privilege('public', 'shop.secret()', 'EXECUTE')::text`
	if got := scanString(t, source.app, anyoneRuns); got != "false" {
		t.Fatalf("before the load PUBLIC may run it: %s", got)
	}
	source.pg.psql(t, claimTable)
	before := scanString(t, source.pg.connect(t, "postgres", "p"), customerTables)
	file := snapshotOf(t, source.pg)

	target := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, targetImage))
	target.register(t)
	target.pg.psql(t, claimTable)
	target.pg.put(t, file, "/tmp/snapshot.dump")
	target.pg.runAs(t, "pg_restore --no-owner --no-privileges -d "+ownerConnection+" /tmp/snapshot.dump")

	// The API's login reads what was loaded.
	api := target.pg.connect(t, roleApp, customerAppPassword)
	if got := scanString(t, api, loadedCounts); got != "5 2 1 1 100" {
		t.Fatalf("the API's login reads %q", got)
	}
	assertCustomerObjects(t, target.pg)
	// Studio's text beside the command says this.
	if got := scanString(t, api, anyoneRuns); got != "true" {
		t.Fatalf("a REVOKE is carried over after all: PUBLIC may run it: %s", got)
	}
	if got := scanString(t, target.pg.connect(t, "postgres", "p"), customerTables); got != before {
		t.Fatalf("tables and rows differ after the load:\nbefore %s\nafter  %s", before, got)
	}

	own := startRolePostgresImage(t, targetImage)
	own.psql(t, "CREATE ROLE "+customerOwner+" LOGIN PASSWORD '"+customerOwnerPassword+"'")
	own.psql(t, "ALTER DATABASE app OWNER TO "+customerOwner)
	own.put(t, file, "/tmp/snapshot.dump")
	own.runAs(t, "pg_restore --no-owner --no-privileges -d "+ownerConnection+" /tmp/snapshot.dump")
	if got := scanString(t, own.connect(t, customerOwner, customerOwnerPassword), loadedCounts); got != "5 2 1 1 100" {
		t.Fatalf("a plain Postgres holds %q", got)
	}
}

func TestSnapshotLoad_Postgres16(t *testing.T) {
	loadIntoNewProject(t, testimages.Postgres16Alpine, testimages.Postgres16Alpine)
}

func TestSnapshotLoad_16Into17(t *testing.T) {
	loadIntoNewProject(t, testimages.Postgres16Alpine, testimages.Postgres17Alpine)
}

func TestSnapshotLoad_Postgres17(t *testing.T) {
	loadIntoNewProject(t, testimages.Postgres17Alpine, testimages.Postgres17Alpine)
}

// shownOlderFileCommand is the command Studio shows for a file downloaded before
// EXC-1334, read from the component that shows it.
func shownOlderFileCommand(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("../../../frontend/src/components/SnapshotLoadHelp.tsx")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`const OLDER_FILE_COMMAND =\s*("(?:[^"\\\n]|\\.)*");`).FindSubmatch(source)
	if found == nil {
		t.Fatal("no OLDER_FILE_COMMAND in the component")
	}
	command, err := strconv.Unquote(string(found[1]))
	if err != nil {
		t.Fatal(err)
	}
	return command
}

// runShownCommand runs the older-file command over /tmp/snapshot.dump as the
// owner's own connection.
func (p *rolePostgres) runShownCommand(t *testing.T) (int, string) {
	t.Helper()
	command := strings.ReplaceAll(shownOlderFileCommand(t), `"<connection string>"`, ownerConnection)
	code, output, err := containerexec.Run(context.Background(), p.container, []string{"sh", "-c",
		"export PGPASSWORD='" + customerOwnerPassword + "'; cd /tmp && { " + command + "; } 2>&1"})
	if err != nil {
		t.Fatal(err)
	}
	return code, output
}

// olderDump is the file a download gave before EXC-1334.
func (p *rolePostgres) olderDump(t *testing.T) []byte {
	t.Helper()
	if _, err := p.execOutput(context.Background(), []string{"pg_dump", "-U", "postgres", "-d", "app", "-Fc",
		"--exclude-schema=auth", "--exclude-table=auth.*", "-f", "/tmp/older.dump"}); err != nil {
		t.Fatal(err)
	}
	file, err := p.container.CopyFileFromContainer(context.Background(), "/tmp/older.dump")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	dump, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return dump
}

// customerTables is every table outside the platform's schemas, with its rows.
const customerTables = `SELECT count(*) || ' tables: ' || string_agg(format('%s.%s=%s', n.nspname, c.relname,
	(xpath('/row/n/text()', query_to_xml(format('SELECT count(*) AS n FROM %I.%I', n.nspname, c.relname), false, true, '')))[1]),
	' ' ORDER BY n.nspname, c.relname)
	FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
	WHERE c.relkind IN ('r','p') AND n.nspname NOT IN ('pg_catalog','information_schema','auth','excalibase','excalibase_cdc','excalibase_claim')`

// claimTable is the platform's own table for the number of its work, as it stands in a project's database.
const claimTable = `CREATE SCHEMA excalibase_claim; CREATE TABLE excalibase_claim.shown (one INT PRIMARY KEY, number BIGINT NOT NULL);
	INSERT INTO excalibase_claim.shown VALUES (1, 7)`

const claimNumberShown = `SELECT number::text FROM excalibase_claim.shown`

// Tables whose names look like the platform's objects are the customer's.
const lookalikeTables = `CREATE TABLE public.excalibase (id int); INSERT INTO public.excalibase VALUES (1), (2), (3);
	CREATE TABLE public.excalibase_cdc (id int); INSERT INTO public.excalibase_cdc VALUES (1);
	CREATE TABLE public.pgaudit_log (id int); INSERT INTO public.pgaudit_log VALUES (1), (2);
	CREATE TABLE public.pg_stat_statements_history (id int); INSERT INTO public.pg_stat_statements_history VALUES (1);
	CREATE TABLE public.cdc_watcher_pub (id int); INSERT INTO public.cdc_watcher_pub VALUES (1);
	CREATE SCHEMA "A"; CREATE TABLE "A".excalibase (id int); INSERT INTO "A".excalibase VALUES (1)`

func TestSnapshotLoad_AnOlderFile_Postgres16(t *testing.T) {
	loadAnOlderFile(t, testimages.Postgres16Alpine)
}

func TestSnapshotLoad_AnOlderFile_Postgres17(t *testing.T) {
	loadAnOlderFile(t, testimages.Postgres17Alpine)
}

func loadAnOlderFile(t *testing.T, image string) {
	t.Helper()
	source := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	source.register(t)
	seedBothLogins(t, source)
	// An extension the platform installed for the project, with an index on it.
	source.pg.psql(t, `CREATE SCHEMA extensions; GRANT USAGE ON SCHEMA extensions TO PUBLIC;
		CREATE EXTENSION pg_trgm SCHEMA extensions; CREATE EXTENSION pg_freespacemap SCHEMA extensions`)
	owner := source.owner(t)
	mustExec(t, owner, lookalikeTables)
	mustExec(t, source.app, `CREATE INDEX books_trgm ON public.books USING gin (title extensions.gin_trgm_ops)`)
	source.pg.psql(t, claimTable)
	before := scanString(t, source.pg.connect(t, "postgres", "p"), customerTables)

	older := source.pg.olderDump(t)
	target := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	target.register(t)
	target.pg.psql(t, claimTable)
	target.pg.put(t, older, "/tmp/snapshot.dump")
	code, output := target.pg.runShownCommand(t)
	after := scanString(t, target.pg.connect(t, "postgres", "p"), customerTables)
	t.Logf("before: %s\nafter:  %s\nexit %d\n%s", before, after, code, output)
	if after != before {
		t.Fatalf("tables and rows differ after the load:\nbefore %s\nafter  %s", before, after)
	}
	if code != 0 || strings.Contains(output, "error:") {
		t.Fatalf("the shown command: exit %d\n%s", code, output)
	}
	if got := scanString(t, target.pg.connect(t, "postgres", "p"), `SELECT string_agg(x, ',' ORDER BY x) FROM (
		SELECT extname::text AS x FROM pg_extension WHERE extname = 'pg_trgm'
		UNION ALL SELECT indexname::text FROM pg_indexes WHERE indexname = 'books_trgm') o`); got != "books_trgm,pg_trgm" {
		t.Fatalf("the extension and its index: %q", got)
	}
	if got := scanString(t, target.pg.connect(t, roleApp, customerAppPassword), loadedCounts); got != "5 2 1 1 100" {
		t.Fatalf("the API's login reads %q", got)
	}
}

// An extension the platform installs for a project (EXC-1083) is turned on in
// the new project first; the file then loads over it.
func TestSnapshotLoad_APlatformExtensionTurnedOnFirst(t *testing.T) {
	image := imagepull.Mirrored("docker.io/pgvector/pgvector:1.0.0-pg16@sha256:e6d8e5e37ceb25639628e11ca011b90ff6f2b7beb9c2698b2575f3b0038a4c30")
	const enable = `CREATE SCHEMA extensions; GRANT USAGE ON SCHEMA extensions TO PUBLIC; CREATE EXTENSION vector SCHEMA extensions`
	source := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	source.register(t)
	source.pg.psql(t, enable)
	mustExec(t, source.owner(t), `CREATE TABLE public.docs (id int, v extensions.vector(2)); INSERT INTO public.docs VALUES (1, '[1,2]')`)
	file := snapshotOf(t, source.pg)

	target := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	target.register(t)
	target.pg.psql(t, enable)
	target.pg.put(t, file, "/tmp/snapshot.dump")
	target.pg.runAs(t, "pg_restore --no-owner --no-privileges -d "+ownerConnection+" /tmp/snapshot.dump")
	if got := scanString(t, target.pg.connect(t, roleApp, customerAppPassword), `SELECT v::text FROM public.docs`); got != "[1,2]" {
		t.Fatalf("the API's login reads %q", got)
	}

	// An older file into such a project reports the schema, and loads the rest.
	older := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, image))
	older.register(t)
	older.pg.psql(t, enable)
	older.pg.put(t, source.pg.olderDump(t), "/tmp/snapshot.dump")
	_, output := older.pg.runShownCommand(t)
	if !strings.Contains(output, `schema "extensions" already exists`) || !strings.Contains(output, "errors ignored on restore: 1") {
		t.Fatalf("the older file over an extension turned on first:\n%s", output)
	}
	if got := scanString(t, older.pg.connect(t, roleApp, customerAppPassword), `SELECT v::text FROM public.docs`); got != "[1,2]" {
		t.Fatalf("the API's login reads %q", got)
	}
}
