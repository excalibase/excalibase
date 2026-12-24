package dbconn

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

func refused() error { return &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED} }

// "nothing was run" is claimed for dial and name failures alone. lib/pq answers ErrBadConn for a
// connection that dropped after the statement was sent, so that one asks to check.
func TestConnectionSaysWhetherAnythingCanHaveRun(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"a refused dial":            {fmt.Errorf("begin tx: %w", refused()), NotRun},
		"a name that is not found":  {&net.DNSError{Err: "no such host"}, NotRun},
		"starting up":               {&pq.Error{Code: "57P03"}, Unreachable},
		"mysql shutting down":       {&mysql.MySQLError{Number: 1053}, Unreachable},
		"a driver's bad connection": {fmt.Errorf("commit: %w", driver.ErrBadConn), Lost},
		"a reset mid statement":     {&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, Lost},
		"a server that hung up":     {io.ErrUnexpectedEOF, Lost},
		"an end of stream":          {io.EOF, Lost},
		"a broken MySQL session":    {mysql.ErrInvalidConn, Lost},
		"shut down by an operator":  {&pq.Error{Code: "57P01"}, Lost},
	}
	for name, c := range cases {
		if got, ok := Connection(c.err); !ok || got != c.want {
			t.Errorf("%s: Connection = %q, %v", name, got, ok)
		}
	}
}

// A statement's own failure stays in the database's words where the statement's words are shown.
func TestConnectionLeavesAStatementsFailureAlone(t *testing.T) {
	for _, err := range []error{nil, errors.New("syntax error"), &mysql.MySQLError{Number: 1064}, &mysql.MySQLError{Number: 1021},
		&pq.Error{Code: "XX000", Message: "my own raise"}, &pq.Error{Code: "08001"}, &pq.Error{Code: "53100"}} {
		if got, ok := Connection(err); ok {
			t.Errorf("%v: Connection = %q", err, got)
		}
	}
}

func TestUnableKeepsTheCallersStatusForAReportedError(t *testing.T) {
	got, status, ok := Unable(&pq.Error{Code: "28000"}, http.StatusBadRequest)
	if !ok || got != Reported || status != http.StatusBadRequest {
		t.Errorf("Unable = %q, %d, %v", got, status, ok)
	}
	got, status, ok = Unable(&pq.Error{Code: "53100"}, http.StatusInternalServerError)
	if !ok || got != DiskFull || status != http.StatusServiceUnavailable {
		t.Errorf("Unable = %q, %d, %v", got, status, ok)
	}
}
