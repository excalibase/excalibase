package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type sweepStore struct {
	tokens     []*domain.AccessToken
	deleted    []string
	failList   bool
	failOnHash string
}

func (s *sweepStore) ListTokensByUser(_ context.Context, userID string) ([]*domain.AccessToken, error) {
	if s.failList {
		return nil, errors.New("db down")
	}
	var mine []*domain.AccessToken
	for _, t := range s.tokens {
		if t.UserID == userID {
			mine = append(mine, t)
		}
	}
	return mine, nil
}

func (s *sweepStore) DeleteToken(_ context.Context, hash string) error {
	if hash == s.failOnHash {
		return errors.New("db down")
	}
	s.deleted = append(s.deleted, hash)
	return nil
}

func newSweepStore() *sweepStore {
	return &sweepStore{tokens: []*domain.AccessToken{
		{TokenHash: "pat-1", UserID: "u1", Scopes: "read"},
		{TokenHash: "session-1", UserID: "u1", Scopes: ScopeSession},
		{TokenHash: "session-2", UserID: "u1", Scopes: ScopeSession},
		{TokenHash: "other", UserID: "u2", Scopes: ScopeSession},
	}}
}

func TestEndCredentials_SessionsGoFirstAndKeepIsKept(t *testing.T) {
	store := newSweepStore()
	revoked, err := EndCredentials(context.Background(), store, "u1", CredentialSweep{Keep: "session-2", AccessKeys: true})
	if err != nil || revoked != 1 {
		t.Fatalf("revoked %d, %v", revoked, err)
	}
	if len(store.deleted) != 2 || store.deleted[0] != "session-1" || store.deleted[1] != "pat-1" {
		t.Fatalf("deleted %v", store.deleted)
	}
}

func TestEndCredentials_AccessKeysStayUnlessAsked(t *testing.T) {
	store := newSweepStore()
	revoked, err := EndCredentials(context.Background(), store, "u1", CredentialSweep{})
	if err != nil || revoked != 0 || len(store.deleted) != 2 {
		t.Fatalf("revoked %d, deleted %v, %v", revoked, store.deleted, err)
	}
	for _, hash := range store.deleted {
		if hash == "pat-1" || hash == "other" {
			t.Fatalf("deleted %s", hash)
		}
	}
}

func TestEndCredentials_SaysWhichStepFailed(t *testing.T) {
	store := newSweepStore()
	store.failList = true
	if _, err := EndCredentials(context.Background(), store, "u1", CredentialSweep{AccessKeys: true}); !errors.Is(err, ErrSessionsNotEnded) {
		t.Fatalf("list failure: %v", err)
	}
	store = newSweepStore()
	store.failOnHash = "session-1"
	if _, err := EndCredentials(context.Background(), store, "u1", CredentialSweep{AccessKeys: true}); !errors.Is(err, ErrSessionsNotEnded) {
		t.Fatalf("session failure: %v", err)
	}
	store = newSweepStore()
	store.failOnHash = "pat-1"
	if _, err := EndCredentials(context.Background(), store, "u1", CredentialSweep{AccessKeys: true}); !errors.Is(err, ErrAccessTokensNotEnded) {
		t.Fatalf("access key failure: %v", err)
	}
}
