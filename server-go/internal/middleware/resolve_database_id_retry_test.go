package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

type unreadableKeys struct{}

func (unreadableKeys) Resolve(context.Context, string) (string, bool, error) {
	return "", false, errors.New("dial tcp: refused")
}

// EXC-1368: a public function called by its db- id is told to come back.
func TestResolveDatabaseID_AFailedLookupSaysWhenToRetry(t *testing.T) {
	handler := ResolveDatabaseID(unreadableKeys{})(http.NotFoundHandler())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/functions/v1/db-abc123/hello", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}
