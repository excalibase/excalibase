package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// EXC-1412: the two lists a person waits at have nine seconds; other requests keep theirs.
func TestTheTwoListsHaveAShorterDeadline(t *testing.T) {
	left := func(method, path string) time.Duration {
		var got time.Duration
		h := RequestDeadline(2 * time.Minute)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if deadline, ok := r.Context().Deadline(); ok {
				got = time.Until(deadline)
			}
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
		return got
	}
	for _, path := range []string{"/api/projects", "/api/projects/", "/api/provision", "/api/provision/"} {
		if got := left(http.MethodGet, path); got > 9*time.Second || got < 8*time.Second {
			t.Errorf("GET %s has %s", path, got)
		}
	}
	for _, other := range [][2]string{{http.MethodPost, "/api/projects"}, {http.MethodGet, "/api/provision/p1"}, {http.MethodGet, "/api/projects/p1/services"}} {
		if got := left(other[0], other[1]); got < time.Minute {
			t.Errorf("%s %s has %s", other[0], other[1], got)
		}
	}
	if got := left(http.MethodPost, "/api/provision"); got != 0 {
		t.Errorf("a create has a deadline: %s", got)
	}
}
