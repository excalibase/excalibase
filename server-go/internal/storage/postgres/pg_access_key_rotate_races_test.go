//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/keyprop"
)

func TestReRotatingTheOldKeyInItsGraceWindowIsRefused(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	keys := seedKeys(t, store, domain.MaxActiveAccessKeys, time.Now().Add(24*time.Hour))
	ctx := credgen.Unchecked(context.Background())
	if _, err := store.RotateAccessKey(ctx, keys[0].KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(24*time.Hour)), rotationGrace, domain.MaxActiveAccessKeys); err != nil {
		t.Fatal(err)
	}
	for _, grace := range []time.Duration{0, rotationGrace} {
		_, err := store.RotateAccessKey(ctx, keys[0].KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(24*time.Hour)), grace, domain.MaxActiveAccessKeys)
		if !errors.Is(err, storage.ErrAccessKeyEnding) {
			t.Fatalf("grace %v: %v, want the key to be about to expire", grace, err)
		}
	}
	if held := activeKeysOf(t, store, keyOwnerID); held != domain.MaxActiveAccessKeys+1 {
		t.Fatalf("%d active keys, want %d", held, domain.MaxActiveAccessKeys+1)
	}
}

func TestKeyWithNoExpiryStaysRotatable(t *testing.T) {
	store := testStore(t)
	seedKeyOwner(t, store)
	forever := newKeyRow(t, keyOwnerID, time.Now())
	forever.ExpiresAt = nil
	if err := store.CreateToken(credgen.Unchecked(context.Background()), forever); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RotateAccessKey(credgen.Unchecked(context.Background()), forever.KeyID, newKeyRow(t, keyOwnerID, time.Now().Add(24*time.Hour)), rotationGrace, domain.MaxActiveAccessKeys); err != nil {
		t.Fatalf("a key that never expires: %v", err)
	}
}

func TestKeyCapHoldsUnderRandomSequences(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	for seed := int64(1); seed <= 40; seed++ {
		owner := fmt.Sprintf("prop-owner-%d", seed)
		user := &domain.User{ID: owner, Username: owner, Email: owner + "@test.example", Role: "user", Active: true}
		if err := store.CreateUser(ctx, user); err != nil {
			t.Fatal(err)
		}
		keyprop.Run(t, keyprop.World{
			Store: store, Owner: owner,
			Held: func() []*domain.AccessToken {
				held, err := store.ListTokensByUser(ctx, owner)
				if err != nil {
					t.Fatal(err)
				}
				return held
			},
			Age: func(passed time.Duration) {
				if _, err := store.db.ExecContext(ctx, `UPDATE access_tokens SET expires_at = expires_at - make_interval(secs => $2) WHERE user_id = $1`, owner, passed.Seconds()); err != nil {
					t.Fatal(err)
				}
			},
		}, seed, 60)
	}
}

func TestRotationAndUserDeleteDoNotDeadlock(t *testing.T) {
	store := testStore(t)
	ctx := credgen.Unchecked(context.Background())
	const rounds = 150
	for round := 0; round < rounds; round++ {
		owner := fmt.Sprintf("racer-%d", round)
		if err := store.CreateUser(ctx, &domain.User{ID: owner, Username: owner, Email: owner + "@test.example", Role: "user", Active: true}); err != nil {
			t.Fatal(err)
		}
		key := newKeyRow(t, owner, time.Now().Add(24*time.Hour))
		if err := store.CreateToken(ctx, key); err != nil {
			t.Fatal(err)
		}
		fresh := newKeyRow(t, owner, time.Now().Add(24*time.Hour))
		var start, done sync.WaitGroup
		start.Add(1)
		errs := make([]error, 2)
		done.Add(2)
		go func() {
			defer done.Done()
			start.Wait()
			_, errs[0] = store.RotateAccessKey(ctx, key.KeyID, fresh, 0, domain.MaxActiveAccessKeys)
		}()
		go func() {
			defer done.Done()
			start.Wait()
			errs[1] = store.DeleteUser(ctx, owner)
		}()
		start.Done()
		done.Wait()
		for _, err := range errs {
			if err != nil && !errors.Is(err, storage.ErrAccessKeyNotRotatable) {
				t.Fatalf("round %d: %#v", round, err)
			}
			if err != nil && strings.Contains(err.Error(), "deadlock") {
				t.Fatalf("round %d deadlocked: %v", round, err)
			}
		}
	}
}
