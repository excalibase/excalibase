//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// An account made by a provider sign-in is marked as having no password, and
// setting any password takes the mark away in the same transaction.
func TestStudioPasswordless_MarkedUntilAPasswordIsSet(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, id := range []string{"pwless-a", "pwless-b"} {
		if err := store.CreateUser(ctx, &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	is := func(id string) bool {
		t.Helper()
		marked, err := store.StudioPasswordless(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return marked
	}
	if is("pwless-a") || is("nobody") {
		t.Fatal("an account is passwordless before it was marked")
	}
	for n := 0; n < 2; n++ {
		if err := store.MarkStudioPasswordless(ctx, "pwless-a"); err != nil {
			t.Fatalf("mark %d: %v", n, err)
		}
	}
	if !is("pwless-a") || is("pwless-b") {
		t.Fatal("the mark is missing, or reached another account")
	}
	if err := store.UpdateUserPassword(ctx, "pwless-b", "hash-b"); err != nil {
		t.Fatal(err)
	}
	if !is("pwless-a") {
		t.Fatal("another account's password change cleared the mark")
	}
	if err := store.UpdateUserPassword(ctx, "PWLESS-A", "hash-a"); err != nil {
		t.Fatal(err)
	}
	if is("pwless-a") {
		t.Fatal("the account has a password and is still marked as having none")
	}
	if err := store.UpdateUserPassword(ctx, "nobody", "hash"); err == nil {
		t.Fatal("an unknown user's password was set")
	}
	if err := store.MarkStudioPasswordless(ctx, "pwless-b"); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteUser(ctx, "pwless-b"); err != nil {
		t.Fatal(err)
	}
	if is("pwless-b") {
		t.Fatal("the mark outlived the account")
	}
}
