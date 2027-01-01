package handler

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
)

// EXC-1070: a database that is down is answered in a sentence, not the dial error.
func TestADownDatabaseIsAnsweredInOneSentence(t *testing.T) {
	down := fmt.Errorf("open: %w", &net.OpError{Op: "dial", Net: "tcp",
		Addr: &net.TCPAddr{IP: net.IPv4(10, 1, 2, 3), Port: 5432}, Err: syscall.ECONNREFUSED})
	answers := map[string]func(w http.ResponseWriter){
		"opening the database": func(w http.ResponseWriter) { (&SchemaHandler{}).handleDBError(w, down) },
		"the table editor":     func(w http.ResponseWriter) { schemaError(w, down, http.StatusInternalServerError) },
		"a refusal status":     func(w http.ResponseWriter) { schemaError(w, down, http.StatusBadRequest) },
		"a realtime switch":    func(w http.ResponseWriter) { writeToggleError(w, down) },
		"a function's migration": func(w http.ResponseWriter) {
			httpSQLFailure(w, "schema migration failed", down, http.StatusUnprocessableEntity)
		},
	}
	for name, answer := range answers {
		rec := httptest.NewRecorder()
		answer(rec)
		body := rec.Body.String()
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, dbconn.NotRun) {
			t.Errorf("%s: %d %s", name, rec.Code, body)
		}
		if strings.Contains(body, "dial") || strings.Contains(body, "5432") {
			t.Errorf("%s: the answer carries the connection error: %s", name, body)
		}
	}
}
