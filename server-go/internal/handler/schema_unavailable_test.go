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

// A database that is broken or cannot be reached is said in the platform's own words (EXC-1070); what
// the customer's own statement did wrong is still the database's sentence.
func TestABrokenOrUnreachableDatabaseIsNotQuoted(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 5432}, Err: errors.New("connection refused")}
	cases := map[string]struct {
		err  error
		says string
	}{
		"not listening":  {refused, "cannot be reached"},
		"connection cut": {fmt.Errorf("query: %w", io.ErrUnexpectedEOF), "cannot be reached"},
		"bad connection": {driver.ErrBadConn, "cannot be reached"},
		"mysql gone":     {mysql.ErrInvalidConn, "cannot be reached"},
		"starting up":    {&pq.Error{Code: "57P03", Message: "the database system is starting up"}, "cannot be reached"},
		"login refused":  {&pq.Error{Code: "28000", Message: `no pg_hba.conf entry for host "10.1.2.3"`}, "cannot be reached"},
		"internal":       {&pq.Error{Code: "XX001", Message: "could not read block 7 in file base/1/2"}, "cannot be reached"},
		"disk full":      {&pq.Error{Code: "53100", Message: `could not extend file "base/1/2"`}, "disk is full"},
		"mysql shutdown": {&mysql.MySQLError{Number: 1053, Message: "Server shutdown in progress"}, "cannot be reached"},
		"mysql disk":     {&mysql.MySQLError{Number: 1021, Message: "Disk full (/var/lib/mysql)"}, "disk is full"},
	}
	for name, tc := range cases {
		for _, code := range []int{http.StatusInternalServerError, http.StatusBadRequest} {
			w := httptest.NewRecorder()
			schemaError(w, fmt.Errorf("list tables: %w", tc.err), code)
			body := w.Body.String()
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(body, tc.says) || strings.Contains(body, "10.1.2.3") || strings.Contains(body, "base/") {
				t.Errorf("%s: %d %s", name, w.Code, body)
			}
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
