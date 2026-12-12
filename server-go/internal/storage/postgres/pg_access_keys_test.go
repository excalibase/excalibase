//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const keyOwnerID = "key-owner"

func seedKeyOwner(t *testing.T, store *Store) {
	t.Helper()
	user := &domain.User{ID: keyOwnerID, Username: keyOwnerID, Email: "key-owner@test.example", Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
}

func mintStoredKey(t *testing.T, store *Store, name string) auth.AccessKey {
	t.Helper()
	key, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	row := &domain.AccessToken{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: keyOwnerID, Name: name,
		SecretHash: auth.HashAccessKeySecret(key.Secret), Scopes: "read", PolicyRef: "policy-x",
	}
	if err := store.CreateToken(credgen.Unchecked(context.Background()), row); err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	return key
}

func TestAccessKeyRoundTripByKeyID(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	key := mintStoredKey(t, store, "ci")
	got, err := store.FindByAccessKeyID(credgen.Unchecked(context.Background()), key.KeyID)
	if err != nil || got == nil {
		t.Fatalf("FindByAccessKeyID: %v %v", got, err)
	}
	if got.KeyID != key.KeyID || got.Status != domain.TokenStatusActive || got.PolicyRef != "policy-x" || got.Scopes != "read" {
		t.Fatalf("row came back as %+v", got)
	}
	if !auth.VerifyAccessKeySecret(key.Secret, got.SecretHash) {
		t.Fatal("stored hash does not verify the secret")
	}
	byHash, _ := store.FindByTokenHash(credgen.Unchecked(context.Background()), key.KeyID)
	if byHash == nil || byHash.KeyID != key.KeyID {
		t.Fatal("a key is not reachable by its token_hash, which is its ID")
	}
}

func TestAccessKeyUnknownIDIsNilNotError(t *testing.T) {
	store := testStore(t)
	got, err := store.FindByAccessKeyID(credgen.Unchecked(context.Background()), "EXCKNOPE")
	if got != nil || err != nil {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestLegacyTokenRowHasNoKeyHalves(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	raw := auth.GenerateToken()
	legacy := &domain.AccessToken{TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw), UserID: keyOwnerID, Name: "old"}
	if err := store.CreateToken(credgen.Unchecked(context.Background()), legacy); err != nil {
		t.Fatal(err)
	}
	got, _ := store.FindByTokenHash(credgen.Unchecked(context.Background()), legacy.TokenHash)
	if got.KeyID != "" || got.SecretHash != "" || got.Status != domain.TokenStatusActive {
		t.Fatalf("legacy row grew key fields: %+v", got)
	}
}

func TestRevokeAccessKeyKeepsTheRowAndHidesItFromTheList(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	key := mintStoredKey(t, store, "ci")
	other := mintStoredKey(t, store, "second")
	ctx := credgen.Unchecked(context.Background())
	if err := store.RevokeAccessKey(ctx, key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeAccessKey(ctx, key.KeyID, time.Now()); err != nil {
		t.Fatalf("second revoke: %v", err)
	}
	got, _ := store.FindByAccessKeyID(ctx, key.KeyID)
	if got == nil || !got.IsRevoked() {
		t.Fatalf("revoked row = %+v", got)
	}
	listed, _ := store.ListTokensByUser(ctx, keyOwnerID)
	if len(listed) != 1 || listed[0].KeyID != other.KeyID {
		t.Fatalf("list after revoke = %+v", listed)
	}
}

func TestAccessKeyIDIsUnique(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	key := mintStoredKey(t, store, "ci")
	dup := &domain.AccessToken{TokenHash: "other-hash", TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: keyOwnerID, Name: "dup", SecretHash: "x"}
	if err := store.CreateToken(credgen.Unchecked(context.Background()), dup); err == nil {
		t.Fatal("a second row took an existing key id")
	}
}

func TestAccessKeyHalvesAreAllOrNothing(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	half := &domain.AccessToken{TokenHash: "h", TokenPrefix: "p", KeyID: "EXCKHALF", UserID: keyOwnerID, Name: "half"}
	if err := store.CreateToken(credgen.Unchecked(context.Background()), half); err == nil {
		t.Fatal("a key id without a secret hash was accepted")
	}
}
