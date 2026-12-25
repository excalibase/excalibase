package handler

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// A sign-in session is opened by signing in and only that way: it has no
// successor, so ending it ends it.
func TestASignInSessionIsNotRotated(t *testing.T) {
	f := newTokenFixture(t)
	session := f.mint("session-kept", tokenUser, auth.ScopeSession, nil)

	w := doAuthRequest(f.r, http.MethodPost, routeAuthTokens+"/"+auth.HashToken(session)+rotateSuffix, session, "")

	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
	if len(f.ts.tokens) != 1 || f.meStatus(session) != http.StatusOK {
		t.Fatalf("the session was replaced: %d tokens", len(f.ts.tokens))
	}
}
