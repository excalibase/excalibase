//go:build integration

package handler

import (
	"net/http"
	"strings"
	"testing"
)

// The organization's owner has a pending account deletion: both ways of accepting say why, and nothing changes.
func TestInviteIsRefusedWhileTheOwnersDeletionWaits(t *testing.T) {
	f := newInviteFixture(t, false)
	token := f.invite(t, inviteeEmail, "developer")
	// The row alone: a request made through the service would also drop the invites the owner sent.
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO account_deletions (user_id, status, requested_by, due_at)
		VALUES ($1, 'pending', 'self', now() + interval '7 days')`, testAliceID); err != nil {
		t.Fatal(err)
	}
	refused := func(what string, code int, body string) {
		t.Helper()
		if code != http.StatusConflict || !strings.Contains(body, "not taking new people at the moment") || strings.Contains(body, "delet") {
			t.Fatalf("%s: %d %s", what, code, body)
		}
	}
	w := f.registerAs("carol", inviteeEmail, token)
	refused("sign-up", w.Code, w.Body.String())
	if u, _ := f.store.FindUserByUsername(t.Context(), "carol"); u != nil {
		t.Fatal("a refused sign-up left an account")
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `DELETE FROM account_deletions`); err != nil {
		t.Fatal(err)
	}
	if w := f.registerAs("carol", inviteeEmail, token); w.Code != http.StatusCreated {
		t.Fatalf("the same invite once the deletion is gone: %d %s", w.Code, w.Body.String())
	}
}
