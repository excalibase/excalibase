package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lib/pq"
)

// EXC-1334: the table screens' refusals say why and what to do.
func TestSchemaErrorExplainsNotOwner(t *testing.T) {
	w := httptest.NewRecorder()
	schemaError(w, &pq.Error{Code: "42501", Message: "must be owner of table books"}, http.StatusInternalServerError)
	if body := w.Body.String(); w.Code != http.StatusForbidden || !strings.Contains(body, "over your own database connection") {
		t.Fatalf("%d %s", w.Code, body)
	}
}
