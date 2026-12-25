package backfill

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/fakesql"
)

// EXC-1297: a MySQL batch puts the session's sql_mode back after its transaction, so database/sql must not be rolling
// that transaction back, and closing the Conn, on a goroutine of its own meanwhile (golang/go#82214). A batch whose
// context ended is still not committed.
func TestApply_ACancelledMySQLBatchEndsItsOwnTransaction(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
	}{
		{"the statement was stopped", context.Canceled},
		{"the statement had finished", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := &fakesql.DB{
				Query: func(string) ([]driver.Value, error) { return []driver.Value{"ANSI_QUOTES"}, nil },
				Exec: func(query string) error {
					if !strings.HasPrefix(query, "UPDATE") {
						return nil
					}
					cancel()
					// long enough for database/sql to claim a transaction it would roll back itself
					time.Sleep(100 * time.Millisecond)
					return tc.failure
				},
			}
			db := server.Open()
			defer db.Close()
			target := SQLTarget{
				Open: func(context.Context) (*sql.DB, error) { return db, nil },
				Plan: Plan{Dialect: MySQL, Statement: Statement{Table: "items", Set: "done = 1"}, Key: "id", BatchSize: 10},
			}

			_, err := target.Apply(ctx, "", false, "10")

			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v", err)
			}
			calls := server.Calls()
			rolledBack := slices.Index(calls, fakesql.Rollback)
			if rolledBack < 0 || server.Sent(fakesql.Commit) || server.Sent(fakesql.AutomaticRollback) {
				t.Fatalf("calls %q", calls)
			}
			if !slices.Equal(calls[rolledBack+1:], []string{"SET SESSION sql_mode = ?"}) {
				t.Fatalf("sql_mode was not put back after the rollback: %q", calls)
			}
		})
	}
}
