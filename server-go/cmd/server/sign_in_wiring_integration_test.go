//go:build integration

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// The sign-in the server really builds knows a pending deletion from a suspension.
func TestTheWiredSignInSaysAnAccountIsWaitingToBeDeleted(t *testing.T) {
	store := pgstore.New(t)
	password := testutil.FixturePassword("leaving-login")
	if err := store.CreateUser(t.Context(), &domain.User{ID: "u-leaving", Username: "leaving", Email: "leaving@example.test",
		PasswordHash: testutil.FixtureVerifiableHash(password), Role: "user"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, cancel_hash) VALUES ('u-leaving', 'pending', 'self', now(), now() + interval '7 days', 'hash-1')`); err != nil {
		t.Fatal(err)
	}
	authHandler, _ := newStudioAuthHandlers(config.AppConfig{LoginAccountFailureCap: handler.DefaultAccountFailureCap}, nil, store, nil, ratelimit.NewMemory(), nil)

	rec := httptest.NewRecorder()
	authHandler.Login(rec, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"leaving","password":"`+password+`"}`)))

	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "cancel link") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}
