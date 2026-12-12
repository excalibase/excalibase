//go:build integration

package sshkeys_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

var baseTime = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

type platformStore interface {
	CreateUser(context.Context, *domain.User) error
	DeleteUser(context.Context, string) error
}

func seedUser(t *testing.T, store platformStore, id string) {
	t.Helper()
	if err := store.CreateUser(context.Background(), &domain.User{ID: id, Username: id, Email: id + "@example.test",
		PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatalf("create user: %v", err)
	}
}

func newKey(t *testing.T, userID, fingerprint string) *sshkeys.Key {
	t.Helper()
	id, err := sshkeys.NewID()
	if err != nil {
		t.Fatal(err)
	}
	return &sshkeys.Key{ID: id, UserID: userID, Name: "laptop", Algorithm: "ssh-ed25519",
		PublicKey: "AAAA" + fingerprint, Fingerprint: fingerprint, CreatedAt: baseTime}
}

func fingerprint(n int) string { return fmt.Sprintf("SHA256:fp%04d", n) }

func TestStore_RoundTripAndOwnership(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ssh-a")
	seedUser(t, platform, "ssh-b")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())

	expires := baseTime.Add(365 * 24 * time.Hour)
	key := newKey(t, "ssh-a", fingerprint(1))
	key.ExpiresAt = &expires
	if err := store.Create(ctx, key, baseTime); err != nil {
		t.Fatal(err)
	}
	listed, err := store.ListByUser(ctx, "ssh-a")
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed = %+v %v", listed, err)
	}
	got := listed[0]
	if got.ID != key.ID || got.Name != "laptop" || got.Algorithm != "ssh-ed25519" || got.Fingerprint != fingerprint(1) ||
		got.PublicKey != key.PublicKey || !got.CreatedAt.Equal(baseTime) || got.ExpiresAt == nil || !got.ExpiresAt.Equal(expires) ||
		got.RevokedAt != nil || got.LastUsedAt != nil || got.LastUsedIP != "" {
		t.Fatalf("got = %+v", got)
	}
	if other, err := store.ListByUser(ctx, "ssh-b"); err != nil || len(other) != 0 {
		t.Fatalf("another user lists %+v %v", other, err)
	}
	if _, err := store.Revoke(ctx, "ssh-b", key.ID, baseTime); !errors.Is(err, sshkeys.ErrNotFound) {
		t.Fatalf("another user revoked it: %v", err)
	}
	revoked, err := store.Revoke(ctx, "ssh-a", key.ID, baseTime.Add(time.Hour))
	if err != nil || revoked.ID != key.ID || revoked.RevokedAt == nil || !revoked.RevokedAt.Equal(baseTime.Add(time.Hour)) {
		t.Fatalf("revoke = %+v %v", revoked, err)
	}
	if _, err := store.Revoke(ctx, "ssh-a", key.ID, baseTime); !errors.Is(err, sshkeys.ErrNotFound) {
		t.Fatalf("a revoked key revoked twice: %v", err)
	}
	if after, _ := store.ListByUser(ctx, "ssh-a"); len(after) != 0 {
		t.Fatalf("a revoked key is still listed: %+v", after)
	}
}

func TestStore_ExpiredKeysStayListed(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ssh-exp")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	past := baseTime.Add(-time.Hour)
	key := newKey(t, "ssh-exp", fingerprint(2))
	key.ExpiresAt = &past
	if err := store.Create(ctx, key, baseTime); err != nil {
		t.Fatal(err)
	}
	if listed, _ := store.ListByUser(ctx, "ssh-exp"); len(listed) != 1 {
		t.Fatalf("an expired key must stay listed so its owner can see and replace it: %+v", listed)
	}
}

func TestStore_ActiveFingerprintIsUniqueAcrossUsers(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ssh-u1")
	seedUser(t, platform, "ssh-u2")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	first := newKey(t, "ssh-u1", fingerprint(3))
	if err := store.Create(ctx, first, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, newKey(t, "ssh-u2", fingerprint(3)), baseTime); !errors.Is(err, sshkeys.ErrKeyInUse) {
		t.Fatalf("a second user took an active key: %v", err)
	}
	if err := store.Create(ctx, newKey(t, "ssh-u1", fingerprint(3)), baseTime); !errors.Is(err, sshkeys.ErrKeyInUse) {
		t.Fatalf("the same user added it twice: %v", err)
	}
	if _, err := store.Revoke(ctx, "ssh-u1", first.ID, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, newKey(t, "ssh-u2", fingerprint(3)), baseTime); err != nil {
		t.Fatalf("a revoked key cannot be re-added by whoever holds it: %v", err)
	}
}

func TestStore_LimitsCountRevokedKeysAndHoldAgainstRaces(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ssh-lim")
	limits := domain.SSHKeyLimits{MaxActive: 3, AddsPerHour: 100, MaxLifetime: 5}
	store := sshkeys.NewPostgresStore(platform.DB(), limits)

	var wg sync.WaitGroup
	results := make(chan error, 8)
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			results <- store.Create(ctx, newKey(t, "ssh-lim", fingerprint(100+n)), baseTime)
		}(n)
	}
	wg.Wait()
	close(results)
	created, refused := 0, 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case errors.Is(err, domain.ErrSSHKeyLimit):
			refused++
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if created != 3 || refused != 5 {
		t.Fatalf("created %d, refused %d; the active limit must hold under parallel adds", created, refused)
	}

	keys, _ := store.ListByUser(ctx, "ssh-lim")
	for _, key := range keys[:2] {
		if _, err := store.Revoke(ctx, "ssh-lim", key.ID, baseTime); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Create(ctx, newKey(t, "ssh-lim", fingerprint(200)), baseTime); err != nil {
		t.Fatalf("one active slot is free: %v", err)
	}
	if err := store.Create(ctx, newKey(t, "ssh-lim", fingerprint(201)), baseTime); err != nil {
		t.Fatalf("two lifetime slots are left: %v", err)
	}
	live, _ := store.ListByUser(ctx, "ssh-lim")
	if len(live) != limits.MaxActive {
		t.Fatalf("setup: %d active keys, want %d", len(live), limits.MaxActive)
	}
	if _, err := store.Revoke(ctx, "ssh-lim", live[0].ID, baseTime); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, newKey(t, "ssh-lim", fingerprint(202)), baseTime); !errors.Is(err, domain.ErrSSHKeyLimit) {
		t.Fatalf("only the lifetime limit can refuse this add (2 of %d active), and it counts revoked keys: %v", limits.MaxActive, err)
	}
}

func TestStore_AddsPerHourWindow(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ssh-hour")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.SSHKeyLimits{MaxActive: 50, AddsPerHour: 2, MaxLifetime: 50})
	for n := 0; n < 2; n++ {
		key := newKey(t, "ssh-hour", fingerprint(300+n))
		key.CreatedAt = baseTime
		if err := store.Create(ctx, key, baseTime); err != nil {
			t.Fatal(err)
		}
	}
	third := newKey(t, "ssh-hour", fingerprint(302))
	third.CreatedAt = baseTime.Add(30 * time.Minute)
	if err := store.Create(ctx, third, baseTime.Add(30*time.Minute)); !errors.Is(err, domain.ErrSSHKeyLimit) {
		t.Fatalf("a third add inside the hour: %v", err)
	}
	later := newKey(t, "ssh-hour", fingerprint(303))
	later.CreatedAt = baseTime.Add(61 * time.Minute)
	if err := store.Create(ctx, later, baseTime.Add(61*time.Minute)); err != nil {
		t.Fatalf("the hour has passed: %v", err)
	}
}

// A deleted account's keys go with it (migration 000185); the sweep still revokes a key left with no account,
// such as one whose account went before that migration's trigger.
func TestStore_DeletedUsersKeysGoWithTheAccountAndOrphansAreSwept(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ssh-gone")
	seedUser(t, platform, "ssh-stays")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	gone := newKey(t, "ssh-gone", fingerprint(400))
	stays := newKey(t, "ssh-stays", fingerprint(401))
	orphan := newKey(t, "ssh-never-existed", fingerprint(402))
	for _, key := range []*sshkeys.Key{gone, stays, orphan} {
		if err := store.Create(ctx, key, baseTime); err != nil {
			t.Fatal(err)
		}
	}
	if err := platform.DeleteUser(ctx, "ssh-gone"); err != nil {
		t.Fatal(err)
	}
	if rows, _ := store.ListByUser(ctx, "ssh-gone"); len(rows) != 0 {
		t.Fatalf("a deleted user's key outlived the account: %+v", rows)
	}
	revoked, err := store.RevokeForDeletedUsers(ctx, baseTime.Add(time.Minute))
	if err != nil || revoked != 1 {
		t.Fatalf("swept %d, %v; want only the key with no account", revoked, err)
	}
	if rows, _ := store.ListByUser(ctx, "ssh-never-existed"); len(rows) != 0 {
		t.Fatalf("a key with no account is still active: %+v", rows)
	}
	if rows, _ := store.ListByUser(ctx, "ssh-stays"); len(rows) != 1 {
		t.Fatalf("a live user's key was touched: %+v", rows)
	}
	if again, err := store.RevokeForDeletedUsers(ctx, baseTime.Add(2*time.Minute)); err != nil || again != 0 {
		t.Fatalf("second sweep revoked %d, %v", again, err)
	}
}
