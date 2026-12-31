//go:build integration

package warmpool

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go"
	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// activityDB is a real Postgres 18 (the major prod runs) with an app database.
type activityDB struct {
	t       *testing.T
	sampler *sql.DB // on the postgres database, as the detector reads
	app     *sql.DB
	dsn     func(database string) string
}

func startActivityDB(t *testing.T) *activityDB {
	t.Helper()
	ctx := context.Background()
	password := testutil.FixturePassword("activity")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres18); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*pgmod.PostgresContainer, error) {
		return pgmod.Run(ctx, testimages.Postgres18, pgmod.WithDatabase("app"), pgmod.WithUsername("tenant"), pgmod.WithPassword(password), pgready.Wait(),
			// As CloudNativePG sets every project database up (EXC-654).
			testcontainers.WithCmdArgs("-c", "shared_preload_libraries=pg_stat_statements", "-c", "pg_stat_statements.track_utility=off"))
	}, func(ctx context.Context, c *pgmod.PostgresContainer) {
		if c != nil {
			_ = c.Terminate(ctx)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(ctx) })
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "5432/tcp")
	db := &activityDB{t: t, dsn: func(database string) string {
		return fmt.Sprintf("postgres://tenant:%s@%s:%s/%s?sslmode=disable", password, host, port.Port(), database)
	}}
	db.sampler = db.open("postgres")
	if _, err := db.sampler.Exec("CREATE EXTENSION pg_stat_statements"); err != nil {
		t.Fatal(err)
	}
	db.app = db.open("app")
	return db
}

func (d *activityDB) open(database string) *sql.DB {
	d.t.Helper()
	db, err := sql.Open("postgres", d.dsn(database))
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = db.Close() })
	return db
}

// sample runs activitySQL as psql -At would print it and parses it.
func (d *activityDB) sample() ActivitySample {
	d.t.Helper()
	// Stats reach the shared counters when a backend flushes; give them a moment.
	time.Sleep(1500 * time.Millisecond)
	// The Kube sampler resolves :stats. to the extension's schema with psql
	// \gset under a pinned search_path; over a driver we resolve it the same way.
	var statsSchema string
	if err := d.sampler.QueryRow(`SELECT quote_ident(n.nspname) FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = 'pg_stat_statements'`).Scan(&statsSchema); err != nil {
		d.t.Fatal(err)
	}
	rows, err := d.sampler.Query(strings.ReplaceAll(activitySQL, ":stats.", statsSchema+"."))
	if err != nil {
		d.t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			d.t.Fatal(err)
		}
		lines = append(lines, line)
	}
	sample, err := parseActivity(strings.Join(lines, "\n"))
	if err != nil {
		d.t.Fatal(err)
	}
	return sample
}

// pinned is one session that stays open, like the engine's pool connection.
func (d *activityDB) pinned(statements ...string) *sql.Conn {
	d.t.Helper()
	conn, err := d.app.Conn(context.Background())
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = conn.Close() })
	run(d.t, conn, statements...)
	return conn
}

func run(t *testing.T, conn *sql.Conn, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := conn.ExecContext(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// Real Postgres, the detector's own query: an idle pool connection that only
// sets and pings is not activity; a client's statement, an open transaction and
// a session that came and went are.
func TestActivityIntegration_TheDetectorsRulesOnARealPostgres(t *testing.T) {
	db := startActivityDB(t)
	// The engine's pool connection: two SETs in one query when it opens, then
	// pgjdbc's empty-query pings.
	engine := db.pinned("SET statement_timeout = 30000; SET idle_in_transaction_session_timeout = 30000", "")
	client := db.pinned("CREATE TABLE items (id int)")
	prev := db.sample()
	if Active(&prev, db.sample()) {
		t.Fatal("a new pool connection read as activity once it was there")
	}

	// Every 15 minutes the pool replaces its connection.
	prev = db.sample()
	db.pinned("SET statement_timeout = 30000; SET idle_in_transaction_session_timeout = 30000")
	if cur := db.sample(); Active(&prev, cur) {
		t.Fatalf("the pool replacing its connection read as activity: %+v -> %+v", prev, cur)
	}

	prev = db.sample()
	run(t, engine, "", "")
	cur := db.sample()
	if Active(&prev, cur) {
		t.Fatalf("pings read as activity: %+v -> %+v", prev, cur)
	}
	for _, b := range cur.Backends {
		if b.Platform {
			t.Errorf("a tenant session read as the platform's: %+v", b)
		}
	}

	prev = cur
	run(t, client, "INSERT INTO items VALUES (1)")
	if cur = db.sample(); !Active(&prev, cur) {
		t.Fatal("an insert read as idle")
	}

	prev = cur
	run(t, client, "BEGIN")
	cur = db.sample()
	if !Active(&prev, cur) {
		t.Fatal("an open transaction read as idle")
	}
	run(t, client, "ROLLBACK")

	prev = db.sample()
	passer := db.open("app")
	if _, err := passer.Exec("SELECT now()"); err != nil {
		t.Fatal(err)
	}
	_ = passer.Close()
	if cur = db.sample(); !Active(&prev, cur) {
		t.Fatal("a session that came and went read as idle")
	}
	prev = cur
	if cur = db.sample(); Active(&prev, cur) {
		t.Fatalf("nothing happened, yet it read as activity: %+v -> %+v", prev, cur)
	}
}

// openAs is a pool on the app database logged in as role, made first.
func (d *activityDB) openAs(role, attributes string) *sql.DB {
	d.t.Helper()
	password := testutil.FixturePassword(role)
	if _, err := d.sampler.Exec(fmt.Sprintf("CREATE ROLE %s LOGIN %s PASSWORD '%s'", role, attributes, password)); err != nil {
		d.t.Fatal(err)
	}
	parsed, err := url.Parse(d.dsn("app"))
	if err != nil {
		d.t.Fatal(err)
	}
	parsed.User = url.UserPassword(role, password)
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		d.t.Fatal(err)
	}
	d.t.Cleanup(func() { _ = db.Close() })
	return db
}

func exec(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.Exec(statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// What the platform does to a database nobody is using: the scheduler's poll, the
// metrics sampler connecting and reading, and rows counted by both. It may sleep.
// One query of a client that connected and left keeps it awake.
func TestActivityIntegration_ThePlatformAloneLetsItSleep(t *testing.T) {
	db := startActivityDB(t)
	exec(t, db.app, "CREATE TABLE jobs (id int); INSERT INTO jobs SELECT generate_series(1, 100)")
	exec(t, db.app, "GRANT SELECT ON jobs TO PUBLIC")
	scheduler := db.openAs("excalibase_scheduler", "")
	exporter := db.openAs("postgres", "SUPERUSER")
	// CNPG's own exporter scrapes as this role (CNPG 1.30 monitoring docs).
	cnpgExporter := db.openAs("cnpg_metrics_exporter", "")
	cnpgExporter.SetMaxIdleConns(0)
	poll := func() {
		exec(t, cnpgExporter, "SELECT count(*) FROM pg_stat_activity")
		exec(t, scheduler, "SELECT count(*) FROM jobs")
		// The sampler opens a new connection every time.
		exporter.SetMaxIdleConns(0)
		exec(t, exporter, "SELECT sum(id) FROM jobs")
		exec(t, exporter, "SELECT pg_database_size(current_database())")
	}
	poll()
	prev := db.sample()
	poll()
	cur := db.sample()
	if Active(&prev, cur) {
		t.Fatalf("the platform's own work read as activity: %+v -> %+v", prev, cur)
	}

	client := db.openAs("app_user", "")
	client.SetMaxIdleConns(0)
	prev = cur
	poll()
	exec(t, client, "SELECT count(*) FROM jobs")
	if cur = db.sample(); !Active(&prev, cur) {
		t.Fatalf("a client's query read as idle: %+v -> %+v", prev, cur)
	}

	// The platform's own probe is marked (EXC-1082) and is still housekeeping: the
	// marker must not turn it into work that keeps a database awake. It runs before
	// the plain ping because pg_stat_statements keeps the text it saw first.
	prev = cur
	exec(t, client, "SELECT "+platformsql.Marker+" 1")
	if cur = db.sample(); Active(&prev, cur) {
		t.Fatalf("a marked platform ping read as activity: %+v -> %+v", prev, cur)
	}

	// A housekeeping query from a client's driver or pool is still not work.
	prev = cur
	exec(t, client, "SELECT 1")
	if cur = db.sample(); Active(&prev, cur) {
		t.Fatalf("a client's ping read as activity: %+v -> %+v", prev, cur)
	}
}
