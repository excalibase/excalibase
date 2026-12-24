package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A locked secret store is said without naming what the platform keeps secrets in.
func TestASchemaScreenNamesNoSecretProductWhenTheStoreIsLocked(t *testing.T) {
	w := httptest.NewRecorder()
	(&SchemaHandler{}).handleDBError(w, errors.New("read login: vault is sealed"))
	body := strings.ToLower(w.Body.String())
	if w.Code != http.StatusServiceUnavailable || strings.Contains(body, "vault") || !strings.Contains(body, "try again") {
		t.Fatalf("%d %s", w.Code, body)
	}
}
