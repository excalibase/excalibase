package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An account a provider sign-in creates has no password anyone holds. It is
// marked so, rather than guessed from its hash later.
func TestOAuthNewAccountIsMarkedAsHavingNoPassword(t *testing.T) {
	h := newOAuthHarness(t, false)
	redirectedTo(t, h.callback("st4te"))
	user, _ := h.identities.FindUserByIdentity(context.Background(), "github", "4242")
	if user == nil || !h.identities.passwordless[user.ID] {
		t.Fatalf("the new account is not marked: %+v, %v", user, h.identities.passwordless)
	}
	if len(h.identities.passwordless) != 1 {
		t.Fatalf("other accounts were marked: %v", h.identities.passwordless)
	}
}

func TestOAuthAccountWhosePasswordWasDiscardedIsMarked(t *testing.T) {
	h := newOAuthHarness(t, false)
	h.users.users["u-dev"] = &domain.User{ID: "u-dev", Username: "dev", Email: "dev@example.com", Active: true, Kind: domain.UserKindHuman, PasswordHash: "set-by-whoever-registered"}
	redirectedTo(t, h.callback("st4te"))
	if !h.identities.passwordless["u-dev"] {
		t.Fatal("the password was discarded and the account is not marked as having none")
	}
}

// Linking a provider to an account whose address was already proven keeps its
// password, so it keeps being asked for it.
func TestOAuthLinkToAVerifiedPasswordAccountIsNotMarked(t *testing.T) {
	h := newOAuthHarness(t, false)
	now := time.Now()
	h.users.users["u-dev"] = &domain.User{ID: "u-dev", Username: "dev", Email: "dev@example.com", Active: true, Kind: domain.UserKindHuman, EmailVerifiedAt: &now}
	h.links.users["u-dev"] = "dev@example.com"
	redirectedTo(t, h.callback("st4te"))
	if len(h.identities.passwordless) != 0 {
		t.Fatalf("an account with a password was marked: %v", h.identities.passwordless)
	}
}

// A mark that cannot be written leaves the account asked for a password it
// does not have: the stricter side. The sign-in itself still goes through.
func TestOAuthSignInSurvivesAMarkThatCannotBeWritten(t *testing.T) {
	h := newOAuthHarness(t, false)
	h.identities.markErr = errors.New("db down")
	delete(h.users.users, "u-dev")
	w := h.callback("st4te")
	if loc := redirectedTo(t, w); loc.Path != "/oauth/complete" || sessionCookie(w) == nil {
		t.Fatalf("sign-in failed: %s", loc)
	}
}

// The hash and the mark are one write: if it fails the sign-in fails and the
// registered password is not left usable.
func TestOAuthDiscardFailsClosedWhenTheMarkCannotBeWritten(t *testing.T) {
	h := newOAuthHarness(t, false)
	h.users.users["u-dev"] = &domain.User{ID: "u-dev", Username: "dev", Email: "dev@example.com", Active: true, Kind: domain.UserKindHuman, PasswordHash: "set-by-whoever-registered"}
	h.identities.markErr = errors.New("db down")
	w := h.callback("st4te")
	if sessionCookie(w) != nil {
		t.Fatal("a session was opened although the password could not be discarded")
	}
}
