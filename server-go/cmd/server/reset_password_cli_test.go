package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const resetUser = "admin"

type resetFake struct {
	hash      string
	tokens    map[string]string // hash -> scopes
	deleteErr error
	dropped   []string // accounts whose open two-step sign-ins were dropped
	dropErr   error
}

func (f *resetFake) DropStudioMFAChallenges(_ context.Context, userID string) error {
	f.dropped = append(f.dropped, userID)
	return f.dropErr
}

func (f *resetFake) FindUserByUsername(context.Context, string) (*domain.User, error) {
	return &domain.User{ID: "u1", Username: resetUser}, nil
}

func (f *resetFake) UpdateUserPassword(_ context.Context, _, hash string) error {
	f.hash = hash
	return nil
}

func (f *resetFake) ListTokensByUser(context.Context, string) ([]*domain.AccessToken, error) {
	var tokens []*domain.AccessToken
	for hash, scopes := range f.tokens {
		tokens = append(tokens, &domain.AccessToken{TokenHash: hash, Scopes: scopes})
	}
	return tokens, nil
}

func (f *resetFake) DeleteToken(_ context.Context, hash string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.tokens, hash)
	return nil
}

func printedPassword(t *testing.T, out string) string {
	t.Helper()
	_, rest, found := strings.Cut(out, "Password: ")
	if !found {
		t.Fatalf("no password printed: %q", out)
	}
	password, _, _ := strings.Cut(rest, "\n")
	return password
}

func TestResetPasswordEndsEverySessionOfTheAccount(t *testing.T) {
	store := &resetFake{tokens: map[string]string{"one": auth.ScopeSession, "two": auth.ScopeSession}}
	var out strings.Builder
	if err := runPasswordReset(context.Background(), store, resetUser, &out); err != nil {
		t.Fatal(err)
	}
	if len(store.tokens) != 0 {
		t.Fatalf("sessions left: %v", store.tokens)
	}
	if !auth.CheckPassword(printedPassword(t, out.String()), store.hash) {
		t.Fatal("the printed password is not the stored one")
	}
}

// The password is already changed: the operator must get it, and must be told the old sessions still work.
func TestResetPasswordThatCannotEndSessionsSaysSoAndStillPrintsThePassword(t *testing.T) {
	store := &resetFake{tokens: map[string]string{"one": auth.ScopeSession}, deleteErr: errors.New("database away")}
	var out strings.Builder
	err := runPasswordReset(context.Background(), store, resetUser, &out)
	if !errors.Is(err, auth.ErrSessionsNotEnded) {
		t.Fatalf("want the sessions failure, got %v", err)
	}
	if !auth.CheckPassword(printedPassword(t, out.String()), store.hash) {
		t.Fatal("the new password was not printed")
	}
}

func TestResetPasswordRevokesAccessKeysAndSaysHowMany(t *testing.T) {
	store := &resetFake{tokens: map[string]string{"session": auth.ScopeSession, "key-a": "", "key-b": "database:read"}}
	var out strings.Builder
	if err := runPasswordReset(context.Background(), store, resetUser, &out); err != nil {
		t.Fatal(err)
	}
	if len(store.tokens) != 0 {
		t.Fatalf("credentials left: %v", store.tokens)
	}
	if !strings.Contains(out.String(), "2 access key(s) revoked") {
		t.Errorf("the output does not say how many keys went: %q", out.String())
	}
	if len(store.dropped) != 1 || store.dropped[0] != "u1" {
		t.Errorf("open two-step sign-ins dropped for %v, want the account", store.dropped)
	}
}

func TestResetPasswordThatCannotDropTheTwoStepSaysSo(t *testing.T) {
	store := &resetFake{tokens: map[string]string{}, dropErr: errors.New("database away")}
	var out strings.Builder
	if err := runPasswordReset(context.Background(), store, resetUser, &out); err == nil {
		t.Fatal("want an error")
	}
}

func TestHelpSaysResetPasswordRevokesAccessKeys(t *testing.T) {
	if !strings.Contains(helpText(), "revokes its access keys") {
		t.Error("the help does not say access keys are revoked")
	}
}
