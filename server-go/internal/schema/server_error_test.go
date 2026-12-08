package schema

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// Only an error the database server itself reported says the statement did not apply.
func TestServerReported(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"postgres lock timeout":          {&pq.Error{Code: "55P03", Message: "canceling statement due to lock timeout"}, true},
		"postgres wrapped":               {fmt.Errorf("exec: %w", &pq.Error{Code: "23505"}), true},
		"mysql lock wait":                {&mysql.MySQLError{Number: 1205}, true},
		"connection lost":                {io.ErrUnexpectedEOF, false},
		"bad connection":                 {errors.New("driver: bad connection"), false},
		"cancelled context":              {context.Canceled, false},
		"deadline":                       {context.DeadlineExceeded, false},
		"a lock busy error from a pq":    {&LockBusyError{Message: "busy", err: &pq.Error{Code: "55P03"}}, true},
		"a lock busy error from nothing": {&LockBusyError{Message: "busy"}, false},
	} {
		if got := ServerReported(tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
