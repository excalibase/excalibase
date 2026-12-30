package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// EXC-1447: a refusal given before anything was sent or saved keeps its "try again" over a break.
func TestARefusalGivenBeforeAnythingRanKeepsItsTryAgain(t *testing.T) {
	cause := errors.New("read tcp: connection reset by peer")
	for name, refuse := range map[string]func(http.ResponseWriter){
		"function lookup":  func(w http.ResponseWriter) { writeLookupNotStarted(w, "p1", cause) },
		"function turn":    func(w http.ResponseWriter) { writeTurnError(w, cause) },
		"sign-in counters": func(w http.ResponseWriter) { writeAttemptsUnavailable(w, cause) },
		"read before a change": func(w http.ResponseWriter) {
			overbreak.NothingRan(w)
			writeReadRefusal(w, cause, http.StatusNotFound, "not found")
		},
		"org standing before a change": func(w http.ResponseWriter) {
			overbreak.NothingRan(w)
			writeOrgGuardError(w, cause)
		},
	} {
		direct := httptest.NewRecorder()
		refuse(direct)
		got := answeredOverABreak(refuse)
		if direct.Code != http.StatusServiceUnavailable || got.Body.String() != direct.Body.String() ||
			got.Header().Get("Retry-After") == "" || got.Header().Get("Retry-After") != direct.Header().Get("Retry-After") {
			t.Errorf("%s: %d %v %s, its own %d %s", name, got.Code, got.Header(), got.Body, direct.Code, direct.Body)
		}
	}
	// A record that is not there is no 503, so the break still replaces it.
	got := answeredOverABreak(func(w http.ResponseWriter) {
		overbreak.NothingRan(w)
		writeReadRefusal(w, nil, http.StatusNotFound, "not found")
	})
	if got.Code != http.StatusServiceUnavailable || got.Header().Get("Retry-After") != "" {
		t.Errorf("not found over a break: %d %s", got.Code, got.Body)
	}
}
