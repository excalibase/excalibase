package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

const testStreamPath = "/stream"

func TestPrometheusMetricsEndpoint(t *testing.T) {
	r := chi.NewRouter()
	RegisterPrometheusHandler(r)

	req := httptest.NewRequest("GET", "/metrics", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("status: got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "go_") {
		t.Error("should contain Go runtime metrics")
	}
}

func TestPrometheusMetricsEndpointIsReadOnly(t *testing.T) {
	r := chi.NewRouter()
	RegisterPrometheusHandler(r)

	for _, method := range []string{"GET", "HEAD"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/metrics", nil))
		if w.Code != http.StatusOK {
			t.Errorf("%s /metrics: got %d, want 200", method, w.Code)
		}
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "PATCH", "OPTIONS", "ZZQ1"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/metrics", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /metrics: got %d, want 405", method, w.Code)
		}
	}
}
