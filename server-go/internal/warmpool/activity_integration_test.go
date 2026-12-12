//go:build integration

package warmpool

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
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
		return pgmod.Run(ctx, testimages.Postgres18, pgmod.WithDatabase("app"), pgmod.WithUsername("tenant"), pgmod.WithPassword(password), pgready.Wait())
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
	rows, err := d.sampler.Query(activitySQL)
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
