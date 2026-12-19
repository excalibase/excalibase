//go:build integration

package postgres

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func storedExpiry(t *testing.T, store *Store, keyID string) *time.Time {
	t.Helper()
	got, err := store.FindByAccessKeyID(credgen.Unchecked(context.Background()), keyID)
	if err != nil || got == nil {
		t.Fatalf("find %s: %v %v", keyID, got, err)
	}
	return got.ExpiresAt
}

func TestShortenAccessKey_MovesTheEndOnlyEarlier(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, 1, time.Now().Add(48*time.Hour))
	ctx := credgen.Unchecked(context.Background())

	sooner := time.Now().Add(time.Hour)
	got, changed, err := store.ShortenAccessKey(ctx, keys[0].KeyID, sooner)
	if err != nil || !changed || got == nil || got.Sub(sooner).Abs() > time.Second {
		t.Fatalf("shorten: %v %v %v", got, changed, err)
	}
	if stored := storedExpiry(t, store, keys[0].KeyID); stored == nil || stored.Sub(sooner).Abs() > time.Second {
		t.Fatalf("stored expiry %v, want %v", stored, sooner)
	}

	// Control: asking for a later end changes nothing and says so.
	later := time.Now().Add(24 * time.Hour)
	got, changed, err = store.ShortenAccessKey(ctx, keys[0].KeyID, later)
	if err != nil || changed || got == nil || got.Sub(sooner).Abs() > time.Second {
		t.Fatalf("a later end: %v %v %v, want the earlier end back, unchanged", got, changed, err)
	}
	if stored := storedExpiry(t, store, keys[0].KeyID); stored.Sub(sooner).Abs() > time.Second {
		t.Fatalf("a later end lengthened the key: %v", stored)
	}
}

func TestShortenAccessKey_AKeyWithNoEndGetsOne(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	forever := newKeyRow(t, keyOwnerID, time.Now())
	forever.ExpiresAt = nil
	ctx := credgen.Unchecked(context.Background())
	if err := store.CreateToken(ctx, forever); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour)
	if _, changed, err := store.ShortenAccessKey(ctx, forever.KeyID, until); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	if stored := storedExpiry(t, store, forever.KeyID); stored == nil {
		t.Fatal("the key still never ends")
	}
}

func TestShortenAccessKey_RefusesARevokedOrUnknownKey(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	key := mintStoredKey(t, store, "ci")
	ctx := credgen.Unchecked(context.Background())
	if err := store.RevokeAccessKey(ctx, key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{key.KeyID, "EXCKNOSUCH"} {
		if _, _, err := store.ShortenAccessKey(ctx, id, time.Now().Add(time.Hour)); !errors.Is(err, storage.ErrAccessKeyGone) {
			t.Errorf("%s: %v, want ErrAccessKeyGone", id, err)
		}
	}
	if got, _ := store.FindByAccessKeyID(ctx, key.KeyID); got == nil || !got.IsRevoked() || got.Status != domain.TokenStatusRevoked {
		t.Fatalf("shortening touched a revoked key: %+v", got)
	}
}

// A shortening and a rotation of the same key at once: whichever order they run in, the old key ends no later than
// the sooner of the two ends asked for.
func TestShortenAccessKey_RacingARotationNeverLeavesTheKeyLivingLonger(t *testing.T) {
	for round := 0; round < 3; round++ {
		store := testStore(t)
		seedKeyOwner(t, store)
		keys := seedKeys(t, store, 1, time.Now().Add(48*time.Hour))
		ctx := credgen.Unchecked(context.Background())
		sooner := time.Now().Add(20 * time.Minute)
		var wait sync.WaitGroup
		wait.Add(2)
		go func() {
			defer wait.Done()
			_, _, _ = store.ShortenAccessKey(ctx, keys[0].KeyID, sooner)
		}()
		go func() {
			defer wait.Done()
			_, _ = store.RotateAccessKey(ctx, keys[0].KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(24*time.Hour)), 3*time.Hour, domain.MaxActiveAccessKeys)
		}()
		wait.Wait()
		// Rotation ending the key at +3h can run after the shortening only if it re-reads the row: it holds the
		// row's lock, so the shortening waits, then sees the +3h end and moves it to +20m. The other order leaves +20m
		// and the rotation refuses a key that ends within its grace. Either way +3h must not be the answer.
		if stored := storedExpiry(t, store, keys[0].KeyID); stored == nil || stored.After(sooner.Add(time.Second)) {
			t.Fatalf("round %d: the key ends %v, later than the shortening asked (%v)", round, stored, sooner)
		}
	}
}
