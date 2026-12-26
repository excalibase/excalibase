//go:build integration

package pgtemplate

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	_ "github.com/lib/pq"
)

var shared = New(func(url string) error {
	db, err := sql.Open("postgres", url)
	if err != nil {
		return err
	}
	_, err = db.Exec(`CREATE TABLE seeded (v text); INSERT INTO seeded VALUES ('from the template')`)
	return errors.Join(err, db.Close())
})

func TestMain(m *testing.M) {
	code := m.Run()
	shared.Shutdown()
	os.Exit(code)
}

func open(t *testing.T, url string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func count(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// What one test leaves behind (rows, a table, an open session holding a lock)
// must be invisible to the next, and its database gone.
func TestWhatATestLeavesBehindCannotReachTheNext(t *testing.T) {
	var leftover *sql.DB
	var name string
	t.Run("leaves data, a table, an open transaction and a lock", func(t *testing.T) {
		// Not closed by the test on purpose.
		var err error
		if leftover, err = sql.Open("postgres", shared.Database(t)); err != nil {
			t.Fatal(err)
		}
		if _, err := leftover.Exec(`INSERT INTO seeded VALUES ('left behind'); CREATE TABLE junk ()`); err != nil {
			t.Fatal(err)
		}
		if err := leftover.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
			t.Fatal(err)
		}
		tx, err := leftover.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`LOCK TABLE seeded; SELECT pg_advisory_lock(1)`); err != nil {
			t.Fatal(err)
		}
	})
	defer func() { _ = leftover.Close() }()

	db := open(t, shared.Database(t))
	if n := count(t, db, `SELECT count(*) FROM seeded`); n != 1 {
		t.Errorf("rows: got %d, want the template's 1", n)
	}
	if n := count(t, db, `SELECT count(*) FROM pg_tables WHERE tablename = 'junk'`); n != 0 {
		t.Error("the earlier test's table is here")
	}
	if n := count(t, db, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'`); n != 0 {
		t.Errorf("advisory locks still held: %d", n)
	}
	var there bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&there); err != nil || there {
		t.Errorf("the earlier database %s still exists: %v %v", name, there, err)
	}
}

func TestTwoDatabasesOfOneTestAreSeparate(t *testing.T) {
	first, second := open(t, shared.Database(t)), open(t, shared.Database(t))
	if _, err := first.Exec(`INSERT INTO seeded VALUES ('first only')`); err != nil {
		t.Fatal(err)
	}
	if n := count(t, second, `SELECT count(*) FROM seeded`); n != 1 {
		t.Errorf("rows in the second database: got %d, want 1", n)
	}
}

func TestServerWideLeftoversAreReported(t *testing.T) {
	db := open(t, shared.Database(t))
	before, err := shared.serverState()
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`CREATE ROLE stray`, `ALTER SYSTEM SET work_mem = '8MB'`} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
		after, err := shared.serverState()
		if err != nil {
			t.Fatal(err)
		}
		if after == before {
			t.Errorf("%s was not noticed", statement)
		}
		before = after
	}
	if _, err := db.Exec(`DROP ROLE stray`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER SYSTEM RESET work_mem`); err != nil {
		t.Fatal(err)
	}
}
