//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func sessionUser(t *testing.T, store *Store, id string) {
	t.Helper()
	user := &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
}

func openSession(t *testing.T, store *Store, userID, hash, method string, expires time.Time) {
	t.Helper()
	now := time.Now()
	token := &domain.AccessToken{TokenHash: hash, TokenPrefix: "exc_", UserID: userID, Name: method, Scopes: "session", CreatedAt: &now, ExpiresAt: &expires}
	origin := domain.StudioSessionOrigin{Method: method, Network: "203.0.113.0/24", Agent: "Firefox on Linux"}
	if err := store.CreateSessionToken(context.Background(), token, origin); err != nil {
		t.Fatal(err)
	}
}

func TestStudioSessionsListOnlyTheAccountsLiveSessions(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	sessionUser(t, store, "u-a")
	sessionUser(t, store, "u-b")
	later := time.Now().Add(time.Hour)
	openSession(t, store, "u-a", "hash-a1", "login", later)
	openSession(t, store, "u-a", "hash-a2", "oauth-github", later)
	openSession(t, store, "u-a", "hash-a-old", "login", time.Now().Add(-time.Minute))
	openSession(t, store, "u-b", "hash-b1", "login", later)
	pat := &domain.AccessToken{TokenHash: "hash-a-pat", TokenPrefix: "exc_", UserID: "u-a", Name: "ci", Scopes: "read,write"}
	if err := store.CreateToken(ctx, pat); err != nil {
		t.Fatal(err)
	}

	sessions, err := store.ListStudioSessions(ctx, "u-a", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("want the two live sessions of u-a, got %+v", sessions)
	}
	for _, s := range sessions {
		if s.ID == "" || s.TokenHash == "" || s.Agent != "Firefox on Linux" || s.Network != "203.0.113.0/24" {
			t.Fatalf("row not filled: %+v", s)
		}
		if s.TokenHash != "hash-a1" && s.TokenHash != "hash-a2" {
			t.Fatalf("listed a credential that is not a live session of u-a: %+v", s)
		}
	}
}

func TestStudioSessionRevokeIsScopedToTheAccount(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	sessionUser(t, store, "u-a")
	sessionUser(t, store, "u-b")
	later := time.Now().Add(time.Hour)
	openSession(t, store, "u-a", "hash-a1", "login", later)
	openSession(t, store, "u-b", "hash-b1", "login", later)
	theirs, err := store.ListStudioSessions(ctx, "u-b", time.Now())
	if err != nil || len(theirs) != 1 {
		t.Fatalf("%v %v", theirs, err)
	}

	if ended, err := store.RevokeStudioSession(ctx, "u-a", theirs[0].ID, ""); err != nil || ended {
		t.Fatalf("another account's session id must match nothing: %v %v", ended, err)
	}
	if ended, err := store.RevokeStudioSession(ctx, "u-a", "not-a-uuid", ""); err != nil || ended {
		t.Fatalf("a malformed id is no session: %v %v", ended, err)
	}
	if tok, _ := store.FindByTokenHash(ctx, "hash-b1"); tok == nil {
		t.Fatal("u-b's session must survive")
	}
	if ended, err := store.RevokeStudioSession(ctx, "u-b", theirs[0].ID, "hash-b1"); err != nil || ended {
		t.Fatalf("the kept session is not ended through this call: %v %v", ended, err)
	}
	if ended, err := store.RevokeStudioSession(ctx, "u-b", theirs[0].ID, ""); err != nil || !ended {
		t.Fatalf("own session: %v %v", ended, err)
	}
	if tok, _ := store.FindByTokenHash(ctx, "hash-b1"); tok != nil {
		t.Fatal("the token behind a revoked session must be gone")
	}
}

func TestStudioSessionsRevokeOthersKeepsTheCurrentAndAccessKeys(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	sessionUser(t, store, "u-a")
	sessionUser(t, store, "u-b")
	later := time.Now().Add(time.Hour)
	openSession(t, store, "u-a", "hash-a1", "login", later)
	openSession(t, store, "u-a", "hash-a2", "login", later)
	openSession(t, store, "u-a", "hash-a3", "login", later)
	openSession(t, store, "u-b", "hash-b1", "login", later)
	pat := &domain.AccessToken{TokenHash: "hash-a-pat", TokenPrefix: "exc_", UserID: "u-a", Name: "ci", Scopes: "read,write"}
	if err := store.CreateToken(ctx, pat); err != nil {
		t.Fatal(err)
	}

	ended, err := store.RevokeOtherStudioSessions(ctx, "u-a", "hash-a1")
	if err != nil || ended != 2 {
		t.Fatalf("want 2 ended, got %d %v", ended, err)
	}
	for hash, alive := range map[string]bool{"hash-a1": true, "hash-a2": false, "hash-a3": false, "hash-b1": true, "hash-a-pat": true} {
		tok, err := store.FindByTokenHash(ctx, hash)
		if err != nil {
			t.Fatal(err)
		}
		if (tok != nil) != alive {
			t.Fatalf("%s alive=%v, want %v", hash, tok != nil, alive)
		}
	}
}

func TestStudioSessionRowGoesWithItsToken(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	sessionUser(t, store, "u-a")
	openSession(t, store, "u-a", "hash-a1", "login", time.Now().Add(time.Hour))
	if err := store.DeleteToken(ctx, "hash-a1"); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM studio_sessions`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the listing row must cascade with its token: %d %v", rows, err)
	}
}

func TestStudioSessionTokenIsNotStoredWithoutItsRow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	sessionUser(t, store, "u-a")
	now := time.Now()
	token := &domain.AccessToken{TokenHash: "hash-a1", TokenPrefix: "exc_", UserID: "u-a", Name: "login", Scopes: "session", CreatedAt: &now}
	// The listing row is refused (no method), so the token inserted before it in the transaction must go too.
	if err := store.CreateSessionToken(ctx, token, domain.StudioSessionOrigin{}); err == nil {
		t.Fatal("a session with no method must be refused")
	}
	if tok, _ := store.FindByTokenHash(ctx, "hash-a1"); tok != nil {
		t.Fatal("no session token may exist without its listing row")
	}
}

func TestStudioRecoveryCodesAreReplacedAndCounted(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	now := time.Now()
	if err := store.ReplaceStudioRecoveryCodes(ctx, id, []string{"n1"}); !errors.Is(err, storage.ErrStudioMFANotEnrolled) {
		t.Fatalf("no factor yet: %v", err)
	}
	if err := store.BeginStudioMFA(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceStudioRecoveryCodes(ctx, id, []string{"n1"}); !errors.Is(err, storage.ErrStudioMFANotEnrolled) {
		t.Fatalf("a pending enrolment is not on: %v", err)
	}
	if err := store.ConfirmStudioMFA(ctx, id, 1, []string{"o1", "o2", "o3"}, now); err != nil {
		t.Fatal(err)
	}
	if used, err := store.UseStudioRecoveryCode(ctx, id, "o1", now); err != nil || !used {
		t.Fatalf("%v %v", used, err)
	}
	if left, err := store.StudioRecoveryCodesLeft(ctx, id); err != nil || left != 2 {
		t.Fatalf("want 2 left, got %d %v", left, err)
	}
	if err := store.ReplaceStudioRecoveryCodes(ctx, id, []string{"n1", "n2", "n3", "n4"}); err != nil {
		t.Fatal(err)
	}
	if used, _ := store.UseStudioRecoveryCode(ctx, id, "o2", now); used {
		t.Fatal("an old code must die with the regeneration")
	}
	if left, err := store.StudioRecoveryCodesLeft(ctx, id); err != nil || left != 4 {
		t.Fatalf("want 4 left, got %d %v", left, err)
	}
}
