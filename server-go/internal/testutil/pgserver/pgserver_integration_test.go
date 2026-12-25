//go:build integration

package pgserver

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	_ "github.com/lib/pq"
)

func TestMain(m *testing.M) {
	code := m.Run()
	Shutdown()
	os.Exit(code)
}

// recorder is a test as Database sees one, keeping what would have failed it.
type recorder struct {
	testing.TB
	cleanups []func()
	failures []string
}

func (r *recorder) Cleanup(f func()) { r.cleanups = append(r.cleanups, f) }
func (r *recorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}
func (r *recorder) Fatalf(format string, args ...any) { r.Errorf(format, args...); panic(errStopped) }
func (r *recorder) Fatal(args ...any)                 { r.Fatalf("%s", fmt.Sprint(args...)) }

func (r *recorder) finish() string {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
	r.cleanups = nil
	return strings.Join(r.failures, "\n")
}

var errStopped = errors.New("the recorded test stopped")

func stopped(f func()) {
	defer func() {
		if got := recover(); got != nil && got != errStopped {
			panic(got)
		}
	}()
	f()
}

func createNotes(dsn string) error {
	return execOn(dsn, `CREATE TABLE notes (body text); CREATE SEQUENCE ids`)
}

func execOn(dsn, statement string) error {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(statement)
	return err
}

func open(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestEachDatabaseStartsFromTheTemplateAlone(t *testing.T) {
	first, second := &recorder{TB: t}, &recorder{TB: t}
	one := Database(first, "notes", createNotes)
	if err := execOn(one, `INSERT INTO notes VALUES ('mine'); SELECT nextval('ids')`); err != nil {
		t.Fatal(err)
	}
	two := Database(second, "notes", func(string) error { return errors.New("the template is prepared once") })
	db := open(t, two)
	var rows, next int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM notes), nextval('ids')`).Scan(&rows, &next); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if rows != 0 || next != 1 {
		t.Errorf("the second database sees %d rows and sequence value %d of the first", rows, next)
	}
	if failed := first.finish() + second.finish(); failed != "" {
		t.Errorf("a test that leaves nothing behind failed: %s", failed)
	}
	if err := execOn(one, `SELECT 1`); err == nil {
		t.Error("the database was not dropped after its test")
	}
}

func TestATemplateThatCannotBePreparedFailsEveryTestThatAsks(t *testing.T) {
	prepared := 0
	broken := func(dsn string) error { prepared++; return execOn(dsn, `CREATE TABLE broken (`) }
	for range 2 {
		asked := &recorder{TB: t}
		stopped(func() { Database(asked, "broken", broken) })
		if failed := asked.finish(); !strings.Contains(failed, "syntax error") {
			t.Errorf("want the preparation's error, got %q", failed)
		}
	}
	if prepared != 1 {
		t.Errorf("a broken template was prepared %d times", prepared)
	}
}

func TestASessionLeftOpenFailsItsTest(t *testing.T) {
	leaking := &recorder{TB: t}
	db := open(t, Database(leaking, "notes", createNotes))
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	if failed := leaking.finish(); !strings.Contains(failed, "left a session open") {
		t.Errorf("an open session was not reported: %q", failed)
	}
}

func TestAChangeToTheSharedServerFailsItsTestAndDoesNotReachTheNext(t *testing.T) {
	for name, statement := range map[string]string{
		"a role":             `CREATE ROLE left_behind`,
		"a server setting":   `ALTER SYSTEM SET work_mem = '5MB'`,
		"a database":         `CREATE DATABASE left_behind`,
		"a role's setting":   `ALTER ROLE platform SET work_mem = '5MB'`,
		"a replication slot": `SELECT pg_create_physical_replication_slot('left_behind')`,
	} {
		t.Run(name, func(t *testing.T) {
			changing := &recorder{TB: t}
			if err := execOn(Database(changing, "notes", createNotes), statement); err != nil {
				t.Fatal(err)
			}
			if failed := changing.finish(); !strings.Contains(failed, "changed the shared server") {
				t.Errorf("not reported: %q", failed)
			}
			next := &recorder{TB: t}
			Database(next, "notes", createNotes)
			if failed := next.finish(); failed != "" {
				t.Errorf("the next test was poisoned: %s", failed)
			}
		})
	}
}

func TestAServerThatDiedIsReplaced(t *testing.T) {
	first := &recorder{TB: t}
	Database(first, "notes", createNotes)
	first.finish()
	Shutdown()
	next := &recorder{TB: t}
	if err := execOn(Database(next, "notes", createNotes), `INSERT INTO notes VALUES ('again')`); err != nil {
		t.Fatal(err)
	}
	killed := current.container
	if err := killed.Terminate(t.Context()); err != nil {
		t.Fatal(err)
	}
	next.finish()
	after := &recorder{TB: t}
	if err := execOn(Database(after, "notes", createNotes), `SELECT 1 FROM notes`); err != nil {
		t.Fatal(err)
	}
	if failed := after.finish(); failed != "" {
		t.Errorf("after the server died: %s", failed)
	}
}
