package schema

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/testutil/fakesql"
	"github.com/lib/pq"
)

// Only a COMMIT the database refused is known to have applied nothing: one with no answer may have been applied.
func TestExecPostgresAtomic_ACommitWithoutAnAnswerIsSaidToBeUnknown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		commit  error
		unknown bool
	}{
		{"the connection was lost", driver.ErrBadConn, true},
		{"the answer was cut off", io.ErrUnexpectedEOF, true},
		{"the server does not know either", &pq.Error{Code: "08007"}, true},
		{"the server refused it", &pq.Error{Code: "23503"}, false},
		{"the transaction had failed", pq.ErrInFailedTransaction, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &fakesql.DB{
				Query:  answering(nil),
				Commit: func() error { return tc.commit },
			}
			db := server.Open()
			defer db.Close()

			_, err := LockPolicy{}.ExecPostgresAtomic(context.Background(), db, cutScript)

			var unknown *CommitUnknownError
			if got := errors.As(err, &unknown); got != tc.unknown || !errors.Is(err, tc.commit) {
				t.Errorf("unknown = %v, err = %v", got, err)
			}
		})
	}
}

// answering is a server that names the transaction "742" and, asked what happened to it, says status.
func answering(status driver.Value) func(string) ([]driver.Value, error) {
	return func(query string) ([]driver.Value, error) {
		switch query {
		case transactionRefSQL:
			return []driver.Value{"742", "cluster/00000001/5"}, nil
		case transactionStatusSQL:
			return []driver.Value{status}, nil
		}
		return []driver.Value{"off"}, nil
	}
}

// EXC-1297: a lost answer to COMMIT is asked about, and only what the database says is believed.
func TestExecPostgresAtomic_ALostCommitAnswerIsAskedAbout(t *testing.T) {
	for _, tc := range []struct {
		name                string
		status              driver.Value
		rolledBack, unknown bool
	}{
		{"committed", "committed", false, false},
		{"aborted", "aborted", true, false},
		{"still in progress", "in progress", false, true},
		{"too old to say, or another database", nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &fakesql.DB{Query: answering(tc.status), Commit: func() error { return driver.ErrBadConn }}
			db := server.Open()
			defer db.Close()

			_, err := LockPolicy{}.ExecPostgresAtomic(context.Background(), db, cutScript)

			assertAskedOutcome(t, err, tc.status == "committed", tc.rolledBack, tc.unknown)
			assertIDReadBeforeCommit(t, server)
		})
	}
}

// A COMMIT still running when the answer is lost is asked about again.
func TestAskTransaction_AsksAgainWhileTheCommitIsStillRunning(t *testing.T) {
	statuses := []driver.Value{"in progress", "committed"}
	server := &fakesql.DB{Query: func(string) ([]driver.Value, error) {
		status := statuses[0]
		statuses = statuses[1:]
		return []driver.Value{status}, nil
	}}
	db := server.Open()
	defer db.Close()

	got := AskTransaction(context.Background(), db, TransactionRef{ID: "742", Database: "cluster/00000001/5"})

	if got != TransactionCommitted {
		t.Fatalf("outcome = %v after %q", got, server.Calls())
	}
}

func assertAskedOutcome(t *testing.T, err error, committed, rolledBack, unknown bool) {
	t.Helper()
	var back *CommitRolledBackError
	var lost *CommitUnknownError
	if errors.As(err, &back) != rolledBack || errors.As(err, &lost) != unknown || (err == nil) != committed {
		t.Fatalf("err = %v", err)
	}
	if lost != nil && lost.Transaction != (TransactionRef{ID: "742", Database: "cluster/00000001/5"}) {
		t.Errorf("transaction = %+v", lost.Transaction)
	}
}

// The id is read while there is still a connection, and a Conn whose commit got no answer is not used again.
func assertIDReadBeforeCommit(t *testing.T, server *fakesql.DB) {
	t.Helper()
	calls := server.Calls()
	if ref, commit := slices.Index(calls, transactionRefSQL), slices.Index(calls, fakesql.Commit); ref < 0 || ref > commit {
		t.Errorf("the id is not read before COMMIT: %q", calls)
	}
	if server.Sent(resetAtomicSessionSQL) {
		t.Errorf("a Conn whose commit got no answer was used again: %q", calls)
	}
}
