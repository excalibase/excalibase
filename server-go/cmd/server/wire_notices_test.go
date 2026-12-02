package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestMountNoticesLeavesTheRouteOutWithoutAHandler(t *testing.T) {
	router := chi.NewRouter()
	mountNotices(router, &handlerDeps{})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/notices/active", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("code %d, want 404", w.Code)
	}
}
