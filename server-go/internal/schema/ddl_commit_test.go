package schema

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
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
				Query:  func(string) ([]driver.Value, error) { return []driver.Value{"off"}, nil },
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
