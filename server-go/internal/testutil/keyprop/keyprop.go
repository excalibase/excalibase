// Package keyprop drives random sequences of access key operations against a
// store and checks that the per-owner key cap holds throughout.
package keyprop

import (
	"context"
	"errors"
	"math/rand"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Store is the part of a token store the sequences use.
type Store interface {
	storage.AccessKeyStore
	storage.CappedAccessKeyStore
	storage.RotatingAccessKeyStore
}

// World is a store plus the two things a test controls: what the owner holds,
// and the passing of time (every expiry moves closer by the given amount).
type World struct {
	Store Store
	Owner string
	Held  func() []*domain.AccessToken
	Age   func(time.Duration)
}

var (
	lifetimes = []time.Duration{30 * time.Minute, 2 * time.Hour, 24 * time.Hour, 0}
	graces    = []time.Duration{0, time.Minute, domain.MaxRotationGrace}
	passes    = []time.Duration{time.Minute, 30 * time.Minute, 2 * time.Hour}
)

// Run applies steps random operations and fails when the owner ever holds more
// than the cap of keys that outlast the longest grace, or more than the cap
// plus one active keys.
func Run(t *testing.T, w World, seed int64, steps int) {
	t.Helper()
	random := rand.New(rand.NewSource(seed))
	var ids []string
	for step := 0; step < steps; step++ {
		switch op := random.Intn(4); {
		case op == 0:
			ids = append(ids, create(t, w, random))
		case op == 1 && len(ids) > 0:
			if id := rotate(t, w, random, ids); id != "" {
				ids = append(ids, id)
			}
		case op == 2 && len(ids) > 0:
			if err := w.Store.RevokeAccessKey(credgen.Unchecked(context.Background()), ids[random.Intn(len(ids))], time.Now()); err != nil {
				t.Fatal(err)
			}
		default:
			w.Age(passes[random.Intn(len(passes))])
		}
		check(t, w, seed, step)
	}
}

func newKey(t *testing.T, owner string, random *rand.Rand) *domain.AccessToken {
	t.Helper()
	key, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	row := &domain.AccessToken{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: owner, Name: "ci",
		SecretHash: auth.HashAccessKeySecret(key.Secret),
	}
	if lifetime := lifetimes[random.Intn(len(lifetimes))]; lifetime > 0 {
		expires := time.Now().Add(lifetime)
		row.ExpiresAt = &expires
	}
	return row
}

func create(t *testing.T, w World, random *rand.Rand) string {
	t.Helper()
	row := newKey(t, w.Owner, random)
	if err := w.Store.CreateAccessKeyCapped(credgen.Unchecked(context.Background()), row, domain.MaxActiveAccessKeys); err != nil {
		if !errors.Is(err, storage.ErrAccessKeyLimit) {
			t.Fatalf("create: %v", err)
		}
	}
	return row.KeyID
}

// rotate returns the new key's ID, or "" when the store refused.
func rotate(t *testing.T, w World, random *rand.Rand, ids []string) string {
	t.Helper()
	fresh := newKey(t, w.Owner, random)
	grace := graces[random.Intn(len(graces))]
	_, err := w.Store.RotateAccessKey(credgen.Unchecked(context.Background()), ids[random.Intn(len(ids))], fresh, grace, domain.MaxActiveAccessKeys)
	switch {
	case err == nil:
		return fresh.KeyID
	case errors.Is(err, storage.ErrAccessKeyLimit), errors.Is(err, storage.ErrAccessKeyNotRotatable), errors.Is(err, storage.ErrAccessKeyEnding):
		return ""
	}
	t.Fatalf("rotate: %v", err)
	return ""
}

func check(t *testing.T, w World, seed int64, step int) {
	t.Helper()
	now := time.Now()
	active, lasting := 0, 0
	for _, key := range w.Held() {
		if !key.CountsAgainstKeyCap(now) {
			continue
		}
		active++
		if !key.EndsWithinGrace(now) {
			lasting++
		}
	}
	if lasting > domain.MaxActiveAccessKeys || active > domain.MaxActiveAccessKeys+1 {
		t.Fatalf("seed %d step %d: %d active keys, %d of them outlasting the longest grace; the cap is %d", seed, step, active, lasting, domain.MaxActiveAccessKeys)
	}
}
