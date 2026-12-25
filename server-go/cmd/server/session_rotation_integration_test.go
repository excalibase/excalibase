//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
)

// A sign-in session is opened only by signing in; an access key is renewed.
func TestTheRotateRouteRefusesASignInSession(t *testing.T) {
	world := newPGWorld(t)
	person := world.signUp("rotating")
	rotate := func(of string) string { return "/api/auth/tokens/" + auth.HashToken(of) + "/rotate" }

	code, body := world.call(person.session, http.MethodPost, rotate(person.session), "")
	if code != http.StatusBadRequest || !strings.Contains(body, "sign in again") {
		t.Fatalf("rotating the session: %d %s", code, body)
	}
	key := world.token(person, map[string]any{})
	if code, body := world.call(person.session, http.MethodPost, rotate(person.session), `{"graceSeconds":60}`); code != http.StatusBadRequest {
		t.Fatalf("rotating the session with a grace window: %d %s", code, body)
	}
	world.setup(person.session, http.MethodGet, "/api/auth/me", "", http.StatusOK)
	// The key's id is what the list shows, and the list shows no session.
	code, body = world.call(person.session, http.MethodGet, "/api/auth/tokens", "")
	var listed []struct{ ID string }
	if err := json.Unmarshal([]byte(body), &listed); code != http.StatusOK || err != nil || len(listed) != 1 || key == "" {
		t.Fatalf("the keys: %d %v %s", code, err, body)
	}
	world.setup(person.session, http.MethodPost, "/api/auth/tokens/"+listed[0].ID+"/rotate", "", http.StatusCreated)
}
