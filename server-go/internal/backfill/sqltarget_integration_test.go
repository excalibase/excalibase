//go:build integration

package backfill

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const fixtureRows = 2500

func postgresDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine, postgres.WithDatabase("app"),
			postgres.WithUsername("app"), postgres.WithPassword("pw"), pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	dsn, _ := container.ConnectionString(ctx, "sslmode=disable")
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	mustExec(t, db, "CREATE TABLE orders (id bigint PRIMARY KEY, total int, note text)")
	mustExec(t, db, fmt.Sprintf("INSERT INTO orders SELECT g, NULL, 'n' FROM generate_series(1, %d) g", fixtureRows))
	return db
}

func mysqlDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.MySQL84); err != nil {
		t.Fatal(err)
	}
	container, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			ContainerRequest: testcontainers.ContainerRequest{
				Image:        testimages.MySQL84,
				Env:          map[string]string{"MYSQL_ROOT_PASSWORD": "pw", "MYSQL_DATABASE": "app"},
				ExposedPorts: []string{"3306/tcp"},
				WaitingFor:   wait.ForLog("port: 3306  MySQL Community Server").WithStartupTimeout(3 * time.Minute),
			},
			Started: true,
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	host, _ := container.Host(ctx)
	port, _ := container.MappedPort(ctx, "3306/tcp")
	config := mysql.NewConfig()
	config.Net, config.Addr, config.User, config.Passwd, config.DBName = "tcp", fmt.Sprintf("%s:%s", host, port.Port()), "root", "pw", "app"
	config.TLSConfig = "skip-verify"
	config.Params = map[string]string{"cte_max_recursion_depth": "100000", "innodb_lock_wait_timeout": "1"}
	connector, err := mysql.NewConnector(config)
	if err != nil {
		t.Fatal(err)
	}
	var _ driver.Connector = connector
	db := sql.OpenDB(connector)
	t.Cleanup(func() { _ = db.Close() })
	mustExec(t, db, "CREATE TABLE orders (id bigint PRIMARY KEY, total int, note text)")
	mustExec(t, db, fmt.Sprintf("INSERT INTO orders WITH RECURSIVE n(g) AS (SELECT 1 UNION ALL SELECT g+1 FROM n WHERE g < %d) SELECT g, NULL, 'n' FROM n", fixtureRows))
	return db
}

func mustExec(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	if _, err := db.Exec(statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func countWhere(t *testing.T, db *sql.DB, where string) int {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM orders WHERE " + where).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func targetFor(t *testing.T, d Dialect, db *sql.DB, update string) SQLTarget {
	t.Helper()
	statement, err := ParseUpdate(update, d)
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{Dialect: d, Statement: statement, Key: "id", BatchSize: 1000}
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	return SQLTarget{Open: func(context.Context) (*sql.DB, error) { return db, nil }, Plan: plan, LockTimeout: time.Second}
}

func eachEngine(t *testing.T, body func(t *testing.T, d Dialect, db *sql.DB)) {
	t.Run("postgres", func(t *testing.T) { body(t, Postgres, postgresDB(t)) })
	t.Run("mysql", func(t *testing.T) { body(t, MySQL, mysqlDB(t)) })
}

const fillTotal = "UPDATE orders SET total = 7 WHERE total IS NULL"

func TestBackfillFillsEveryRowInBatches(t *testing.T) {
	eachEngine(t, func(t *testing.T, d Dialect, db *sql.DB) {
		got, err := Run(context.Background(), targetFor(t, d, db, fillTotal), &memStore{}, Progress{}, Options{})
		if err != nil || got.Status != StatusDone || got.Batches != 3 || got.Rows != fixtureRows {
			t.Fatalf("got %+v %v", got, err)
		}
		if left := countWhere(t, db, "total IS NULL"); left != 0 {
			t.Fatalf("%d rows left", left)
		}
	})
}

func TestBackfillStopsAndResumesWithoutDoingARowTwice(t *testing.T) {
	eachEngine(t, func(t *testing.T, d Dialect, db *sql.DB) {
		target := targetFor(t, d, db, "UPDATE orders SET note = 'done'")
		stopped, err := Run(context.Background(), target, &memStore{stopAt: 2}, Progress{}, Options{})
		if err == nil || stopped.Batches != 1 || stopped.Rows != 1000 {
			t.Fatalf("stopped %+v %v", stopped, err)
		}
		if got := countWhere(t, db, "note = 'done'"); got != 1000 {
			t.Fatalf("first batch committed %d rows", got)
		}
		resumed, err := Run(context.Background(), target, &memStore{}, stopped, Options{})
		if err != nil || resumed.Rows != fixtureRows || resumed.Batches != 3 {
			t.Fatalf("resumed %+v %v", resumed, err)
		}
	})
}

func TestBackfillWaitsForALockInsteadOfFailing(t *testing.T) {
	eachEngine(t, func(t *testing.T, d Dialect, db *sql.DB) {
		holder, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := holder.Exec("UPDATE orders SET note = 'held' WHERE id = 5"); err != nil {
			t.Fatal(err)
		}
		store := &memStore{}
		release := time.AfterFunc(3*time.Second, func() { _ = holder.Commit() })
		defer release.Stop()
		got, err := Run(context.Background(), targetFor(t, d, db, fillTotal), store, Progress{},
			Options{LockBackoff: 100 * time.Millisecond, MaxBackoff: 200 * time.Millisecond})
		if err != nil || got.Status != StatusDone || got.Rows != fixtureRows {
			t.Fatalf("got %+v %v", got, err)
		}
		waited := false
		for _, saved := range store.saved {
			waited = waited || saved.Status == StatusWaiting
		}
		if !waited {
			t.Fatal("never reported waiting for a lock")
		}
	})
}

func TestBackfillSurvivesAWrongColumnAsAFailureNotAHang(t *testing.T) {
	eachEngine(t, func(t *testing.T, d Dialect, db *sql.DB) {
		got, err := Run(context.Background(), targetFor(t, d, db, "UPDATE orders SET missing = 1"), &memStore{}, Progress{}, Options{})
		if err == nil || got.Status != StatusFailed || !strings.Contains(strings.ToLower(got.Message), "missing") {
			t.Fatalf("got %+v %v", got, err)
		}
	})
}

// A project owner can switch standard_conforming_strings off for their
// database; the batch pins it on, so the scanner's reading of a quote is the
// server's, and no statement widens its key range.
func TestBackfillIsNotWidenedByANonStandardStringSetting(t *testing.T) {
	db := postgresDB(t)
	mustExec(t, db, "ALTER DATABASE app SET standard_conforming_strings = off")
	db.SetConnMaxLifetime(time.Nanosecond)
	hostile := `UPDATE orders SET note = 'a\'' , total = 1 WHERE true --'`
	statement, err := ParseUpdate(hostile, Postgres)
	if err != nil {
		return // refused outright is as good
	}
	plan := Plan{Dialect: Postgres, Statement: statement, Key: "id", BatchSize: 1000}
	target := SQLTarget{Open: func(context.Context) (*sql.DB, error) { return db, nil }, Plan: plan, LockTimeout: time.Second}
	_, _ = Run(context.Background(), target, &memStore{}, Progress{}, Options{})
	if changed := countWhere(t, db, "total = 1"); changed != 0 {
		t.Fatalf("%d rows changed outside the key range", changed)
	}
}

func TestBackfillWalksAUUIDKey(t *testing.T) {
	db := postgresDB(t)
	mustExec(t, db, "CREATE TABLE tokens (id uuid PRIMARY KEY DEFAULT gen_random_uuid(), used boolean)")
	mustExec(t, db, "INSERT INTO tokens (used) SELECT NULL FROM generate_series(1, 2300)")
	statement, err := ParseUpdate("UPDATE tokens SET used = false WHERE used IS NULL", Postgres)
	if err != nil {
		t.Fatal(err)
	}
	plan := Plan{Dialect: Postgres, Statement: statement, Key: "id", BatchSize: 1000}
	target := SQLTarget{Open: func(context.Context) (*sql.DB, error) { return db, nil }, Plan: plan, LockTimeout: time.Second}
	got, err := Run(context.Background(), target, &memStore{}, Progress{}, Options{})
	if err != nil || got.Status != StatusDone || got.Rows != 2300 {
		t.Fatalf("got %+v %v", got, err)
	}
}

// A MySQL session that starts in ANSI_QUOTES and NO_BACKSLASH_ESCAPES: the
// batch pins its own mode so a quote reads as the scanner read it, and the
// connection goes back to the pool in the mode it came with.
func TestBackfillPinsMySQLModeAndPutsItBack(t *testing.T) {
	db := mysqlDB(t)
	const mode = "ANSI_QUOTES,NO_BACKSLASH_ESCAPES"
	db.SetMaxOpenConns(1)
	mustExec(t, db, "SET SESSION sql_mode = '"+mode+"'")
	got, err := Run(context.Background(), targetFor(t, MySQL, db, `UPDATE orders SET note = 'it\'s' WHERE total IS NULL`), &memStore{}, Progress{}, Options{})
	if err != nil || got.Status != StatusDone || got.Rows != fixtureRows {
		t.Fatalf("got %+v %v", got, err)
	}
	if changed := countWhere(t, db, "note LIKE 'it_s'"); changed != fixtureRows {
		t.Fatalf("%d rows read the quote as the scanner did, want %d", changed, fixtureRows)
	}
	var restored string
	if err := db.QueryRow("SELECT @@session.sql_mode").Scan(&restored); err != nil || restored != mode {
		t.Fatalf("session mode is %q (%v), want %q", restored, err, mode)
	}
}
