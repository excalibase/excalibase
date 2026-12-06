//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type passwordlessProbe struct {
	t     *testing.T
	store *Store
}

func (p passwordlessProbe) marked(id string) bool {
	p.t.Helper()
	marked, err := p.store.StudioPasswordless(context.Background(), id)
	if err != nil {
		p.t.Fatal(err)
	}
	return marked
}

func (p passwordlessProbe) must(err error) {
	p.t.Helper()
	if err != nil {
		p.t.Fatal(err)
	}
}

func newPasswordlessProbe(t *testing.T) passwordlessProbe {
	t.Helper()
	p := passwordlessProbe{t: t, store: testStore(t)}
	for _, id := range []string{"pwless-a", "pwless-b"} {
		p.must(p.store.CreateUser(context.Background(), &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	}
	return p
}

// An account made by a provider sign-in is marked as having no password, and
// setting any password takes the mark away in the same transaction.
func TestStudioPasswordless_MarkedUntilAPasswordIsSet(t *testing.T) {
	p := newPasswordlessProbe(t)
	ctx := context.Background()
	if p.marked("pwless-a") || p.marked("nobody") {
		t.Fatal("an account is passwordless before it was marked")
	}
	p.must(p.store.MarkStudioPasswordless(ctx, "pwless-a"))
	p.must(p.store.MarkStudioPasswordless(ctx, "pwless-a"))
	if !p.marked("pwless-a") || p.marked("pwless-b") {
		t.Fatal("the mark is missing, or reached another account")
	}
	p.must(p.store.UpdateUserPassword(ctx, "pwless-b", "hash-b"))
	if !p.marked("pwless-a") {
		t.Fatal("another account's password change cleared the mark")
	}
	p.must(p.store.UpdateUserPassword(ctx, "PWLESS-A", "hash-a"))
	if p.marked("pwless-a") {
		t.Fatal("the account has a password and is still marked as having none")
	}
	if err := p.store.UpdateUserPassword(ctx, "nobody", "hash"); err == nil {
		t.Fatal("an unknown user's password was set")
	}
}

func TestStudioPasswordless_TheMarkGoesWithTheAccount(t *testing.T) {
	p := newPasswordlessProbe(t)
	ctx := context.Background()
	p.must(p.store.MarkStudioPasswordless(ctx, "pwless-b"))
	p.must(p.store.DeleteUser(ctx, "pwless-b"))
	if p.marked("pwless-b") {
		t.Fatal("the mark outlived the account")
	}
}
