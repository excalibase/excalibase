package schema

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil/fakesql"
	"github.com/lib/pq"
)

const (
	cutScript = "CREATE TABLE cut_off (id int)"
	// claimWait is long enough for database/sql's own goroutine to have claimed the transaction of a cancelled context.
	claimWait = 100 * time.Millisecond
)

// cutOff is a server on which the context ends while the statement runs: the statement fails with failure, and the
// ROLLBACK leaves the session bad, as lib/pq leaves it.
func cutOff(cancel context.CancelFunc, statement string, failure error) *fakesql.DB {
	return &fakesql.DB{
		Exec: func(query string) error {
			if query != statement {
				return nil
			}
			cancel()
			time.Sleep(claimWait)
			return failure
		},
		Query: func(query string) ([]driver.Value, error) {
			if query == statement {
				cancel()
				time.Sleep(claimWait)
				return nil, failure
			}
			return []driver.Value{"off"}, nil
		},
		Rollback: func() error {
			time.Sleep(claimWait)
			return driver.ErrBadConn
		},
	}
}

// assertOnlyRolledBack is that after the script the session saw nothing but database/sql's own ROLLBACK.
func assertOnlyRolledBack(t *testing.T, server *fakesql.DB) {
	t.Helper()
	calls := server.Calls()
	after := calls[slices.Index(calls, cutScript)+1:]
	if !slices.Equal(after, []string{fakesql.AutomaticRollback}) {
		t.Fatalf("the Conn was used around the automatic rollback: %q", calls)
	}
}

// EXC-1297: database/sql rolls a cancelled transaction back and closes its sql.Conn from a goroutine of its own, and
// a statement sent on that Conn meanwhile can find no connection behind it and panic (golang/go#82214).
func TestExecPostgresAtomic_ACancelledRunSendsNothingAfterItsTransaction(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := cutOff(cancel, cutScript, context.Canceled)
	db := server.Open()
	defer db.Close()

	_, err := LockPolicy{Timeout: time.Second}.ExecPostgresAtomicWithin(ctx, db, cutScript, time.Minute)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	assertOnlyRolledBack(t, server)
}

// A run without a limit of its own names the server's, which has to be read while the Conn is still surely open.
func TestExecPostgresAtomic_ATimeoutOfACancelledRunIsNamedWithoutUsingTheConnAgain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := cutOff(cancel, cutScript, &pq.Error{Code: "57014", Message: "canceling statement due to statement timeout"})
	server.Query = func(query string) ([]driver.Value, error) {
		if query == "SHOW default_transaction_read_only" {
			return []driver.Value{"off"}, nil
		}
		return []driver.Value{int64(30000)}, nil
	}
	db := server.Open()
	defer db.Close()

	_, err := LockPolicy{Timeout: time.Second}.ExecPostgresAtomic(ctx, db, cutScript)

	var stopped *StatementTimeoutError
	if !errors.As(err, &stopped) || stopped.Limit != 30*time.Second {
		t.Fatalf("err = %v", err)
	}
	assertOnlyRolledBack(t, server)
}

func TestExecPostgresAtomic_SetsItsSettingsForTheTransactionAndCleansUpAfterACommit(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		settings     []string
	}{
		{"our lock timeout", cutScript, []string{"SET LOCAL standard_conforming_strings = on", "SET LOCAL lock_timeout = 1000"}},
		{"the script's own", "SET lock_timeout = '9s'", []string{"SET LOCAL standard_conforming_strings = on"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &fakesql.DB{Query: func(string) ([]driver.Value, error) { return []driver.Value{"off"}, nil }}
			db := server.Open()
			defer db.Close()

			if _, err := (LockPolicy{Timeout: time.Second}).ExecPostgresAtomic(context.Background(), db, tc.script); err != nil {
				t.Fatal(err)
			}

			calls := server.Calls()
			script := slices.Index(calls, tc.script)
			commit := slices.Index(calls, fakesql.Commit)
			if script < len(tc.settings) || !slices.Equal(calls[script-len(tc.settings):script], tc.settings) {
				t.Errorf("the settings do not come right before the script: %q", calls)
			}
			if commit < 0 || !slices.Equal(calls[commit+1:], []string{resetAtomicSessionSQL}) {
				t.Errorf("after the commit: %q", calls)
			}
		})
	}
}

// A script's own session settings survive its COMMIT, so a connection that cannot be reset must not be pooled.
func TestExecPostgresAtomic_AConnectionThatCannotBeResetIsNotPooled(t *testing.T) {
	server := &fakesql.DB{
		Exec: func(query string) error {
			if query == resetAtomicSessionSQL {
				return errors.New("no reset")
			}
			return nil
		},
		Query: func(string) ([]driver.Value, error) { return []driver.Value{"off"}, nil },
	}
	db := server.Open()
	defer db.Close()

	for range 2 {
		if _, err := (LockPolicy{}).ExecPostgresAtomic(context.Background(), db, cutScript); err != nil {
			t.Fatal(err)
		}
	}

	if server.Connects() != 2 {
		t.Fatalf("%d sessions were opened, want a new one for the second run", server.Connects())
	}
}

// The read-only routes drop their Conn after the transaction, so database/sql must not be closing it for them.
func TestReadOnlyCalls_ACancelledCallRollsBackItself(t *testing.T) {
	const query = "SELECT 1"
	for _, tc := range []struct {
		name, statement string
		call            func(context.Context, *fakesql.DB) QueryResult
	}{
		{"postgres query", query, func(ctx context.Context, server *fakesql.DB) QueryResult {
			db := server.Open()
			defer db.Close()
			return NewIntrospector().ExecuteReadOnlyQuery(ctx, db, query)
		}},
		{"postgres explain", explainPlain + query, func(ctx context.Context, server *fakesql.DB) QueryResult {
			db := server.Open()
			defer db.Close()
			return NewIntrospector().ExplainQuery(ctx, db, query)
		}},
		{"mysql query", query, func(ctx context.Context, server *fakesql.DB) QueryResult {
			db := server.Open()
			defer db.Close()
			catalog := NewMySQLCatalog().WithKiller(func(context.Context, *sql.DB, int64) error { return nil })
			return catalog.ExecuteReadOnlyQuery(ctx, db, query)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := cutOff(cancel, tc.statement, context.Canceled)
			connectionID := server.Query
			server.Query = func(sent string) ([]driver.Value, error) {
				if sent == "SELECT CONNECTION_ID()" {
					return []driver.Value{int64(1)}, nil
				}
				return connectionID(sent)
			}

			result := tc.call(ctx, server)

			if result.Error == "" || !server.Sent(tc.statement) {
				t.Fatalf("result = %+v, calls %q", result, server.Calls())
			}
			if !server.Sent(fakesql.Rollback) || server.Sent(fakesql.AutomaticRollback) {
				t.Fatalf("calls %q", server.Calls())
			}
		})
	}
}

// ended is a context that has ended and whose Done never fires, as when the backoff timer is picked first.
type ended struct{}

func (ended) Deadline() (time.Time, bool) { return time.Time{}, false }
func (ended) Done() <-chan struct{}       { return nil }
func (ended) Err() error                  { return context.Canceled }
func (ended) Value(any) any               { return nil }

func TestSleepBackoff_ACallThatEndedIsNotRetried(t *testing.T) {
	if sleepBackoff(ended{}, time.Millisecond) {
		t.Fatal("a retry would open a transaction for a call that ended")
	}
}
