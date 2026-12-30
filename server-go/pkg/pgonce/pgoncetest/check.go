package pgoncetest

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// ways is every form in which database/sql sends a statement by itself again.
var ways = map[string]func(db *sql.DB, query string) error{
	"Exec": func(db *sql.DB, query string) error {
		_, err := db.Exec(query)
		return err
	},
	"PreparedExec": func(db *sql.DB, query string) error {
		statement, err := db.Prepare(query + " $1")
		if err != nil {
			return err
		}
		defer func() { _ = statement.Close() }()
		_, err = statement.Exec("v")
		return err
	},
	"Query": func(db *sql.DB, query string) error {
		var n int
		return db.QueryRow(query).Scan(&n)
	},
	"QueryValues": func(db *sql.DB, query string) error {
		var n int
		return db.QueryRow(query+" $1", "v").Scan(&n)
	},
	"Prepared": func(db *sql.DB, query string) error {
		statement, err := db.Prepare(query + " $1")
		if err != nil {
			return err
		}
		defer func() { _ = statement.Close() }()
		var n int
		return statement.QueryRow("v").Scan(&n)
	},
}

// Check loses one answer to a write and to a read, in every way, on a new and on a kept connection.
// The write must arrive once and be told; the read is answered when readsAgain, else told. A read sent
// with Exec has no answer to give, so it counts as a write.
func Check(t *testing.T, address func(*Server) string, readsAgain bool, open func(dsn string) (*sql.DB, error)) {
	t.Helper()
	for name, way := range ways {
		for _, kept := range []bool{false, true} {
			for _, query := range []string{"INSERT INTO marked", "SELECT marked"} {
				server := Start(t, "marked")
				db := poolFor(t, address(server), kept, open)
				server.Lose.Store(1)
				err := way(db, query)
				again := readsAgain && query == "SELECT marked" && !strings.HasSuffix(name, "Exec")
				if wrong := judge(server.Seen.Load(), err, again); wrong != "" {
					t.Errorf("%s kept=%v %q: %s; told %v", name, kept, query, wrong, err)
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
func poolFor(t *testing.T, dsn string, kept bool, open func(dsn string) (*sql.DB, error)) *sql.DB {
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
