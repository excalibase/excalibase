//go:build integration

package postgres

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func newKeyRow(t *testing.T, userID string, expires time.Time) *domain.AccessToken {
	t.Helper()
	key, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	return &domain.AccessToken{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: userID, Name: "ci",
		SecretHash: auth.HashAccessKeySecret(key.Secret), ExpiresAt: &expires,
	}
}

func activeKeysOf(t *testing.T, store *Store, userID string) int {
	t.Helper()
	var held int
	if err := store.db.QueryRow(countActiveAccessKeysSQL, userID, time.Now().UTC()).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func TestKeyCapHoldsUnderConcurrentCreates(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	const attempts = 16
	results := make(chan error, attempts)
	var start sync.WaitGroup
	start.Add(1)
	for i := 0; i < attempts; i++ {
		go func() {
			start.Wait()
			results <- store.CreateAccessKeyCapped(credgen.Unchecked(context.Background()), newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), domain.MaxActiveAccessKeys)
		}()
	}
	start.Done()
	created, refused := 0, 0
	for i := 0; i < attempts; i++ {
		switch err := <-results; {
		case err == nil:
			created++
		case errors.Is(err, storage.ErrAccessKeyLimit):
			refused++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if created != domain.MaxActiveAccessKeys || refused != attempts-created {
		t.Fatalf("created %d, refused %d of %d parallel creates", created, refused, attempts)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != domain.MaxActiveAccessKeys {
		t.Fatalf("%d active keys stored, want %d", held, domain.MaxActiveAccessKeys)
	}
}

func TestRevokedExpiredAndLegacyDoNotHoldSlots(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	ctx := credgen.Unchecked(context.Background())
	live := newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour))
	if err := store.CreateAccessKeyCapped(ctx, live, 2); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAccessKeyCapped(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 2); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAccessKeyCapped(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 2); !errors.Is(err, storage.ErrAccessKeyLimit) {
		t.Fatalf("third key: %v, want the limit", err)
	}
	if err := store.RevokeAccessKey(ctx, live.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAccessKeyCapped(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 2); err != nil {
		t.Fatalf("a revoked key did not free its slot: %v", err)
	}
	raw := auth.GenerateToken()
	legacy := &domain.AccessToken{TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw), UserID: keyOwnerID, Name: "old"}
	if err := store.CreateToken(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != 2 {
		t.Fatalf("legacy token changed the count to %d", held)
	}
}

func TestExpiredKeyDoesNotHoldASlot(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	ctx := credgen.Unchecked(context.Background())
	for i := 0; i < 2; i++ {
		if err := store.CreateToken(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateAccessKeyCapped(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 2); err != nil {
		t.Fatalf("expired keys held slots: %v", err)
	}
}

func TestHolderOverTheCapKeepsKeysAndIsRefusedMore(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	ctx := credgen.Unchecked(context.Background())
	for i := 0; i < 4; i++ {
		if err := store.CreateToken(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateAccessKeyCapped(ctx, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 2); !errors.Is(err, storage.ErrAccessKeyLimit) {
		t.Fatalf("over the cap: %v, want the limit", err)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != 4 {
		t.Fatalf("existing keys were touched: %d left of 4", held)
	}
}
