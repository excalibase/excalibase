package main

import (
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/go-chi/chi/v5"
)

// EXC-1053: newer chi routes the QUERY method, so a route that takes every method would start serving it.
// Nothing here is written for QUERY and no policy row names it: the router answers 405, as it always has.
func TestQueryMethodIsRefusedOnEveryRoute(t *testing.T) {
	harness, _ := policyRouter(t)
	var patterns []string
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == "QUERY" {
			patterns = append(patterns, pattern)
		}
		return nil
	}
	if err := chi.Walk(harness.router.(*chi.Mux), walk); err != nil {
		t.Fatal(err)
	}
	if len(patterns) == 0 {
		t.Fatal("no route takes QUERY: this guard and the refusal can both go")
	}
	for _, pattern := range patterns {
		w := httptest.NewRecorder()
		harness.router.ServeHTTP(w, httptest.NewRequest("QUERY", concreteRequestPath(pattern), nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("QUERY %s answered %d, want 405", pattern, w.Code)
		}
	}
}

// mountedRoutes returns every method + pattern the router registers.
func mountedRoutes(t *testing.T, router http.Handler) []routepolicy.Key {
	t.Helper()
	mux, ok := router.(*chi.Mux)
	if !ok {
		t.Fatal("buildRouter must return a *chi.Mux")
	}
	var keys []routepolicy.Key
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		// The router refuses QUERY before any route (query_method_test.go).
		if method != "QUERY" {
			keys = append(keys, routepolicy.Key{Method: method, Pattern: pattern})
		}
		return nil
	}
	if err := chi.Walk(mux, walk); err != nil {
		t.Fatalf("walk router: %v", err)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	return keys
}
