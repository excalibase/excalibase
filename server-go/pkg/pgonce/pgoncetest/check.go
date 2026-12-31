package pgoncetest

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// statement is one statement, written out whole in both forms: none is put together at run time.
type statement struct{ plain, valued string }

var (
	write = statement{plain: "INSERT INTO marked", valued: "INSERT INTO marked $1"}
	read  = statement{plain: "SELECT marked", valued: "SELECT marked $1"}
)

// ways is every form in which database/sql sends a statement by itself again.
var ways = map[string]func(db *sql.DB, s statement) error{
	"Exec": func(db *sql.DB, s statement) error {
		_, err := db.Exec(s.plain)
		return err
	},
	"PreparedExec": func(db *sql.DB, s statement) error {
		prepared, err := db.Prepare(s.valued)
		if err != nil {
			return err
		}
		defer func() { _ = prepared.Close() }()
		_, err = prepared.Exec("v")
		return err
	},
	"Query": func(db *sql.DB, s statement) error {
		var n int
		return db.QueryRow(s.plain).Scan(&n)
	},
	"QueryValues": func(db *sql.DB, s statement) error {
		var n int
		return db.QueryRow(s.valued, "v").Scan(&n)
	},
	"Prepared": func(db *sql.DB, s statement) error {
		prepared, err := db.Prepare(s.valued)
		if err != nil {
			return err
		}
		defer func() { _ = prepared.Close() }()
		var n int
		return prepared.QueryRow("v").Scan(&n)
	},
}

// Check loses one answer to a write and to a read, in every way, on a new and on a kept connection.
// The write must arrive once and be told; the read is answered when readsAgain, else told. A read sent
// with Exec has no answer to give, so it counts as a write.
func Check(t testing.TB, address func(*Server) string, readsAgain bool, open func(dsn string) (*sql.DB, error)) {
	t.Helper()
	for name, way := range ways {
		for _, kept := range []bool{false, true} {
			for _, s := range []statement{write, read} {
				server := Start(t, "marked")
				db := poolFor(t, address(server), kept, open)
				server.Lose.Store(1)
				err := way(db, s)
				again := readsAgain && s == read && !strings.HasSuffix(name, "Exec")
				if wrong := judge(server.Seen.Load(), err, again); wrong != "" {
					t.Errorf("%s kept=%v %q: %s; told %v", name, kept, s.plain, wrong, err)
				}
			}
		}
	}
}

// judge says what is wrong: a repeated read arrives twice and is answered, anything else once and is told.
func judge(arrived int64, told error, again bool) string {
	want := int64(1)
	if again {
		want = 2
	}
	if arrived != want || (told == nil) != again {
		return fmt.Sprintf("arrived %d times, want %d", arrived, want)
	}
	return ""
}

// poolFor opens a pool that ends with the test; a kept one has a connection already.
func poolFor(t testing.TB, dsn string, kept bool, open func(dsn string) (*sql.DB, error)) *sql.DB {
	t.Helper()
	db, err := open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if kept {
		if err := db.QueryRow("SELECT 1").Scan(new(int)); err != nil {
			t.Fatal(err)
		}
	}
	return db
}
