package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

// EXC-965: the refusal a browser gets from a single host with no function runtime carries the project's
// CORS grant, so the page can read the message instead of seeing an opaque CORS error.
func gatedPublicRouter(available bool) http.Handler {
	h := NewFunctionHandler(nil, nil, nil, nil, nil, "")
	h.SetCorsStore(&fakeCorsStore{origins: map[string][]string{"proj_p1": {corsStoreOrigin}}})
	router := chi.NewRouter()
	router.With(h.PublicRequireFunctions(available)).HandleFunc("/functions/v1/{projectId}/{fnId}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	return router
}

func publicCall(router http.Handler, method, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/functions/v1/proj_p1/hello", nil)
	req.Header.Set("Origin", origin)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestPublicRequireFunctions_RefusalCarriesTheProjectsCORSGrant(t *testing.T) {
	router := gatedPublicRouter(false)
	granted := publicCall(router, http.MethodPost, corsStoreOrigin)
	if granted.Code != http.StatusServiceUnavailable || granted.Header().Get("Access-Control-Allow-Origin") != corsStoreOrigin {
		t.Fatalf("listed origin: %d, allow-origin %q", granted.Code, granted.Header().Get("Access-Control-Allow-Origin"))
	}
	other := publicCall(router, http.MethodPost, corsOtherOrigin)
	if other.Code != http.StatusServiceUnavailable || other.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unlisted origin: %d, allow-origin %q; no grant for an origin the project does not list", other.Code, other.Header().Get("Access-Control-Allow-Origin"))
	}
	if pre := publicCall(router, http.MethodOptions, corsStoreOrigin); pre.Code != http.StatusNoContent {
		t.Fatalf("preflight from a listed origin: %d, want 204 so the real call can be read", pre.Code)
	}
}

func TestPublicRequireFunctions_PassesThroughWhenARuntimeIsOffered(t *testing.T) {
	if got := publicCall(gatedPublicRouter(true), http.MethodPost, corsStoreOrigin); got.Code != http.StatusTeapot {
		t.Fatalf("offered: %d, want the route's own answer", got.Code)
	}
}
