package handler

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// EXC-1097: a missing login is told in the customer's words; where the platform keeps it goes to the log only.
func TestSchemaHandleDBError_AMissingLoginNamesNoInternals(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	w := httptest.NewRecorder()
	(&SchemaHandler{}).handleDBError(w, errors.New("read excalibase_app credentials for proj-a: secret not found"))

	if w.Code != http.StatusNotFound {
		t.Errorf("status %d", w.Code)
	}
	body := strings.ToLower(w.Body.String())
	if strings.Contains(body, "vault") || !strings.Contains(body, "contact support") {
		t.Errorf("body %q", body)
	}
	if !strings.Contains(logged.String(), "proj-a") {
		t.Errorf("the cause was not logged: %q", logged.String())
	}
}
