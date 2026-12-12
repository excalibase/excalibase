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

const (
	rotationGrace  = time.Hour
	rotationRacers = 12
)

// seedKeys stores count active keys for the owner and returns them.
func seedKeys(t *testing.T, store *Store, count int, expires time.Time) []*domain.AccessToken {
	t.Helper()
	keys := make([]*domain.AccessToken, 0, count)
	for i := 0; i < count; i++ {
		key := newKeyRow(t, keyOwnerID, expires)
		if err := store.CreateToken(credgen.Unchecked(context.Background()), key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

// rotateTogether rotates every key rotationRacers times at once and returns the errors.
func rotateTogether(t *testing.T, store *Store, keys []*domain.AccessToken, grace time.Duration) []error {
	t.Helper()
	results := make(chan error, rotationRacers*len(keys))
	var start sync.WaitGroup
	start.Add(1)
	for _, key := range keys {
		for i := 0; i < rotationRacers; i++ {
			go func() {
				start.Wait()
				_, err := store.RotateAccessKey(credgen.Unchecked(context.Background()), key.KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), grace, domain.MaxActiveAccessKeys)
				results <- err
			}()
		}
	}
	start.Done()
	errs := make([]error, 0, cap(results))
	for i := 0; i < cap(results); i++ {
		errs = append(errs, <-results)
	}
	return errs
}

func countErrors(errs []error, target error) (matching int) {
	for _, err := range errs {
		if (target == nil && err == nil) || (target != nil && errors.Is(err, target)) {
			matching++
		}
	}
	return matching
}

func TestRotatingAnExpiredKeyIsRefusedAndStoresNothing(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	expired := newKeyRow(t, keyOwnerID, time.Now().Add(-time.Hour))
	if err := store.CreateToken(credgen.Unchecked(context.Background()), expired); err != nil {
		t.Fatal(err)
	}
	for _, grace := range []time.Duration{0, rotationGrace} {
		_, err := store.RotateAccessKey(credgen.Unchecked(context.Background()), expired.KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), grace, domain.MaxActiveAccessKeys)
		if !errors.Is(err, storage.ErrAccessKeyNotRotatable) {
			t.Fatalf("grace %v: %v, want not rotatable", grace, err)
		}
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != 0 {
		t.Fatalf("a refused rotation stored %d keys", held)
	}
}

func TestRotatingARevokedKeyIsRefused(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	key := seedKeys(t, store, 1, time.Now().Add(time.Hour))[0]
	if err := store.RevokeAccessKey(credgen.Unchecked(context.Background()), key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RotateAccessKey(credgen.Unchecked(context.Background()), key.KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 0, domain.MaxActiveAccessKeys); !errors.Is(err, storage.ErrAccessKeyNotRotatable) {
		t.Fatalf("revoked key: %v, want not rotatable", err)
	}
}

func TestChainedGraceRotationsStopAtOneExtraKey(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, domain.MaxActiveAccessKeys, time.Now().Add(24*time.Hour))
	ctx := credgen.Unchecked(context.Background())
	first := newKeyRow(t, keyOwnerID, time.Now().Add(24*time.Hour))
	if _, err := store.RotateAccessKey(ctx, keys[0].KeyID, first, rotationGrace, domain.MaxActiveAccessKeys); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RotateAccessKey(ctx, first.KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), rotationGrace, domain.MaxActiveAccessKeys); !errors.Is(err, storage.ErrAccessKeyLimit) {
		t.Fatalf("chained grace rotation: %v, want the limit", err)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("%d active keys, want %d", held, domain.MaxActiveAccessKeys+1)
	}
	if _, err := store.RotateAccessKey(ctx, first.KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 0, domain.MaxActiveAccessKeys); err != nil {
		t.Fatalf("no-grace rotation must stay allowed: %v", err)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("no-grace rotation changed the count to %d", held)
	}
}

func TestOverCapHolderRotatesWithoutGraceOnly(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, 4, time.Now().Add(24*time.Hour))
	ctx := credgen.Unchecked(context.Background())
	if _, err := store.RotateAccessKey(ctx, keys[0].KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), rotationGrace, domain.MaxActiveAccessKeys); !errors.Is(err, storage.ErrAccessKeyLimit) {
		t.Fatalf("over the cap with grace: %v, want the limit", err)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != 4 {
		t.Fatalf("a refused rotation changed the count to %d", held)
	}
	if _, err := store.RotateAccessKey(ctx, keys[0].KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour)), 0, domain.MaxActiveAccessKeys); err != nil {
		t.Fatalf("over the cap without grace: %v", err)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != 4 {
		t.Fatalf("rotation without grace changed the count to %d", held)
	}
}

func TestParallelRotationsOfOneKeyWithoutGraceStoreOneKey(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, 1, time.Now().Add(24*time.Hour))
	errs := rotateTogether(t, store, keys, 0)
	if done, refused := countErrors(errs, nil), countErrors(errs, storage.ErrAccessKeyNotRotatable); done != 1 || refused != rotationRacers-1 {
		t.Fatalf("%d rotations done, %d refused, of %d", done, refused, rotationRacers)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != 1 {
		t.Fatalf("%d active keys, want 1", held)
	}
}

func TestParallelRotationsOfTwoKeysWithoutGraceKeepTheCount(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, domain.MaxActiveAccessKeys, time.Now().Add(24*time.Hour))
	errs := rotateTogether(t, store, keys, 0)
	if done := countErrors(errs, nil); done != len(keys) {
		t.Fatalf("%d rotations done, want one per key", done)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != domain.MaxActiveAccessKeys {
		t.Fatalf("%d active keys, want %d", held, domain.MaxActiveAccessKeys)
	}
}

func TestParallelGraceRotationsNeverPassOneExtraKey(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, domain.MaxActiveAccessKeys, time.Now().Add(24*time.Hour))
	errs := rotateTogether(t, store, keys, rotationGrace)
	if done := countErrors(errs, nil); done != 1 {
		t.Fatalf("%d grace rotations done, want 1", done)
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("%d active keys, want %d", held, domain.MaxActiveAccessKeys+1)
	}
}

func TestRotationThatCannotStoreTheNewKeyKeepsTheOldOne(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, 2, time.Now().Add(24*time.Hour))
	clash := newKeyRow(t, keyOwnerID, time.Now().Add(time.Hour))
	clash.TokenHash = keys[1].TokenHash
	if _, err := store.RotateAccessKey(credgen.Unchecked(context.Background()), keys[0].KeyID, clash, 0, domain.MaxActiveAccessKeys); err == nil {
		t.Fatal("a rotation that could not store the new key succeeded")
	}
	found, err := store.FindByAccessKeyID(credgen.Unchecked(context.Background()), keys[0].KeyID)
	if err != nil || found == nil || found.IsRevoked() {
		t.Fatalf("the old key was lost: %v %+v", err, found)
	}
}
