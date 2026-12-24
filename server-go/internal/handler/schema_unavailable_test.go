package handler

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// answered is what a schema call says for err.
func answered(err error, code int) (int, string) {
	w := httptest.NewRecorder()
	schemaError(w, fmt.Errorf("list tables: %w", err), code)
	return w.Code, w.Body.String()
}

var codesAsked = []int{http.StatusInternalServerError, http.StatusBadRequest}

// A database that cannot be reached is said in the platform's own words (EXC-1070); nothing was sent,
// so the caller may try again.
func TestAnUnreachableDatabaseIsNotQuoted(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 5432}, Err: errors.New("connection refused")}
	cases := map[string]error{
		"not listening":  refused,
		"mysql gone":     &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")},
		"starting up":    &pq.Error{Code: "57P03", Message: "the database system is starting up"},
		"mysql shutdown": &mysql.MySQLError{Number: 1053, Message: "Server shutdown in progress"},
	}
	for name, err := range cases {
		for _, code := range codesAsked {
			status, body := answered(err, code)
			if status != http.StatusServiceUnavailable || !strings.Contains(body, "cannot be reached") || strings.Contains(body, "10.1.2.3") {
				t.Errorf("%s: %d %s", name, status, body)
			}
		}
	}
}

// A connection lost on the way may have carried a change that was applied: the caller is told to look,
// never just to repeat it.
func TestALostConnectionDoesNotAskForARepeat(t *testing.T) {
	cases := map[string]error{
		"cut":              io.ErrUnexpectedEOF,
		"closed":           io.EOF,
		"bad connection":   driver.ErrBadConn,
		"mysql invalid":    mysql.ErrInvalidConn,
		"read failed":      &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")},
		"shut down":        &pq.Error{Code: "57P01", Message: "terminating connection due to administrator command"},
		"crash of another": &pq.Error{Code: "57P02", Message: "terminating connection because of crash of another server process"},
	}
	for name, err := range cases {
		status, body := answered(err, http.StatusInternalServerError)
		if status != http.StatusServiceUnavailable || !strings.Contains(body, "check whether the change was applied before repeating it") || strings.Contains(body, "try again") {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
}

// An error a statement raised says nothing about the database being reachable: the customer's own
// dblink, library or RAISE ends in these classes. The text is not repeated, as it can name files and
// addresses of the platform.
func TestAnErrorAStatementRaisedIsNotCalledUnreachable(t *testing.T) {
	for name, err := range map[string]error{
		"their dblink":   &pq.Error{Code: "08001", Message: "could not establish connection"},
		"their library":  &pq.Error{Code: "58P01", Message: `could not access file "$libdir/nope"`},
		"their raise":    &pq.Error{Code: "XX000", Message: "my own words"},
		"a broken block": &pq.Error{Code: "XX001", Message: "could not read block 7 in file base/1/2"},
		"login refused":  &pq.Error{Code: "28000", Message: `no pg_hba.conf entry for host "10.1.2.3"`},
	} {
		for _, code := range codesAsked {
			status, body := answered(err, code)
			if status != code || !strings.Contains(body, "the database reported an error") || strings.Contains(body, "reached") ||
				strings.Contains(body, "10.1.2.3") || strings.Contains(body, "base/") || strings.Contains(body, "libdir") {
				t.Errorf("%s: %d %s", name, status, body)
			}
		}
	}
}

func TestAFullDiskIsSaidAsSuch(t *testing.T) {
	for name, err := range map[string]error{
		"postgres": &pq.Error{Code: "53100", Message: `could not extend file "base/1/2"`},
		"mysql":    &mysql.MySQLError{Number: 1021, Message: "Disk full (/var/lib/mysql)"},
	} {
		status, body := answered(err, http.StatusInternalServerError)
		if status != http.StatusServiceUnavailable || !strings.Contains(body, "disk is full") || strings.Contains(body, "base/") {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
}

func TestTheCustomersOwnMistakeIsStillQuoted(t *testing.T) {
	for _, err := range []error{
		&pq.Error{Code: "42703", Message: `column "nope" does not exist`},
		&pq.Error{Code: "57014", Message: "canceling statement due to statement timeout"},
		&mysql.MySQLError{Number: 1054, Message: `Unknown column 'nope'`},
	} {
		w := httptest.NewRecorder()
		schemaError(w, err, http.StatusInternalServerError)
		if w.Code == http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "cannot be reached") {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
	}
}
