//go:build integration

package sshkeys_test

import (
	"context"
	"errors"
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func pendingRecord(t *testing.T, userID string, n int) sshkeys.PendingRecord {
	t.Helper()
	key := newKey(t, userID, fingerprint(n))
	expires := baseTime.AddDate(1, 0, 0)
	key.ExpiresAt = &expires
	return sshkeys.PendingRecord{Hash: "pending-" + key.ID, Key: *key, CreatedAt: baseTime, ConfirmBy: baseTime.Add(domain.SSHKeyConfirmTTL)}
}

func TestPending_BurnsOnceForItsUserAndNeverCountsAsAKey(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "pend-a")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	record := pendingRecord(t, "pend-a", 1)
	if err := store.StorePending(ctx, record); err != nil {
		t.Fatal(err)
	}
	if keys, _ := store.ListByUser(ctx, "pend-a"); len(keys) != 0 {
		t.Fatalf("a pending key is listed as a key: %+v", keys)
	}
	if err := store.Create(ctx, newKey(t, "pend-b", fingerprint(1)), baseTime); err != nil {
		t.Fatalf("a pending key held the fingerprint against someone who registered it: %v", err)
	}
	// That key is now another account's, so the race below uses a second one.
	record = pendingRecord(t, "pend-a", 4)
	if err := store.StorePending(ctx, record); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ConfirmPending(ctx, "pend-b", record.Hash, baseTime); !errors.Is(err, sshkeys.ErrNoPending) {
		t.Fatalf("another user used the link: %v", err)
	}

	const parallel = 8
	var wg sync.WaitGroup
	won := make(chan *sshkeys.Key, parallel)
	for n := 0; n < parallel; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := store.ConfirmPending(ctx, "pend-a", record.Hash, baseTime.Add(time.Minute)); err == nil {
				won <- got
			} else if !errors.Is(err, sshkeys.ErrNoPending) {
				t.Errorf("unexpected error %v", err)
			}
		}()
	}
	wg.Wait()
	close(won)
	if len(won) != 1 {
		t.Fatalf("%d requests used one link; exactly one may", len(won))
	}
	got := <-won
	if got.ID != record.Key.ID || got.UserID != "pend-a" || got.Name != record.Key.Name || got.Algorithm != record.Key.Algorithm ||
		got.PublicKey != record.Key.PublicKey || got.Fingerprint != record.Key.Fingerprint ||
		got.ExpiresAt == nil || !got.ExpiresAt.Equal(*record.Key.ExpiresAt) {
		t.Fatalf("confirmed = %+v", got)
	}
}

func TestPending_KeepsNoExpiryAndPurgesOldRows(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	forever := pendingRecord(t, "pend-c", 2)
	forever.Key.ExpiresAt = nil
	old := pendingRecord(t, "pend-c", 3)
	old.CreatedAt = baseTime.Add(-3 * time.Hour)
	for _, record := range []sshkeys.PendingRecord{forever, old} {
		if err := store.StorePending(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	purged, err := store.PurgePending(ctx, baseTime.Add(-2*time.Hour))
	if err != nil || purged != 1 {
		t.Fatalf("purged %d, %v", purged, err)
	}
	if _, err := store.ConfirmPending(ctx, "pend-c", old.Hash, baseTime); !errors.Is(err, sshkeys.ErrNoPending) {
		t.Fatalf("the old row survived: %v", err)
	}
	got, err := store.ConfirmPending(ctx, "pend-c", forever.Hash, baseTime)
	if err != nil || got.ExpiresAt != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func remindable(t *testing.T, store *sshkeys.PostgresStore, userID string, n int, created, expires time.Time) *sshkeys.Key {
	t.Helper()
	key := newKey(t, userID, fingerprint(n))
	key.CreatedAt, key.ExpiresAt = created, &expires
	if err := store.Create(credgen.Unchecked(context.Background()), key, created); err != nil {
		t.Fatal(err)
	}
	return key
}

func createWithoutExpiry(t *testing.T, store *sshkeys.PostgresStore, userID string, n int, created time.Time) {
	t.Helper()
	key := newKey(t, userID, fingerprint(n))
	key.CreatedAt = created
	if err := store.Create(credgen.Unchecked(context.Background()), key, created); err != nil {
		t.Fatal(err)
	}
}

func checkReminders(t *testing.T, reminders []sshkeys.ExpiryReminder, wantDays map[string]int) {
	t.Helper()
	for _, reminder := range reminders {
		if reminder.DaysLeft != wantDays[reminder.Key.ID] || reminder.Email != "rem-a@example.test" || reminder.Key.Fingerprint == "" || reminder.Key.ExpiresAt == nil {
			t.Fatalf("reminder = %+v", reminder)
		}
	}
}

func claimedIDs(reminders []sshkeys.ExpiryReminder) []string {
	ids := []string{}
	for _, reminder := range reminders {
		ids = append(ids, reminder.Key.ID)
	}
	sort.Strings(ids)
	return ids
}

// Each reminder is claimed once, 14 and 3 days before the expiry, and only for
// a live key of a live account that has existed longer than the notice.
func TestExpiryReminders_ClaimEachStageOnce(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	for _, id := range []string{"rem-a", "rem-gone"} {
		seedUser(t, platform, id)
	}
	store := sshkeys.NewPostgresStore(platform.DB(), domain.SSHKeyLimits{MaxActive: 50, AddsPerHour: 50, MaxLifetime: 50})
	day := 24 * time.Hour
	longAgo := baseTime.Add(-300 * day)
	in10 := remindable(t, store, "rem-a", 1, longAgo, baseTime.Add(10*day))
	in2 := remindable(t, store, "rem-a", 2, longAgo, baseTime.Add(2*day))
	in20 := remindable(t, store, "rem-a", 3, longAgo, baseTime.Add(20*day))
	remindable(t, store, "rem-a", 4, longAgo, baseTime.Add(-day))
	// A key whose whole life is exactly the notice: its owner chose that expiry, so no reminder.
	remindable(t, store, "rem-a", 5, baseTime.Add(-day), baseTime.Add(2*day))
	revoked := remindable(t, store, "rem-a", 6, longAgo, baseTime.Add(10*day))
	if _, err := store.Revoke(ctx, "rem-a", revoked.ID, baseTime); err != nil {
		t.Fatal(err)
	}
	remindable(t, store, "rem-gone", 7, longAgo, baseTime.Add(10*day))
	if err := platform.DeleteUser(ctx, "rem-gone"); err != nil {
		t.Fatal(err)
	}
	createWithoutExpiry(t, store, "rem-a", 8, longAgo)
	// A deactivated account gets neither notice.
	if err := platform.CreateUser(ctx, &domain.User{ID: "rem-off", Username: "rem-off", Email: "rem-off@example.test", PasswordHash: "x", Role: "user", Active: false}); err != nil {
		t.Fatal(err)
	}
	remindable(t, store, "rem-off", 9, longAgo, baseTime.Add(10*day))
	remindable(t, store, "rem-off", 10, longAgo, baseTime.Add(2*day))

	first, err := store.ClaimExpiryReminders(ctx, baseTime)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{in10.ID, in2.ID}
	sort.Strings(want)
	if got := claimedIDs(first); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("claimed %v, want %v", got, want)
	}
	checkReminders(t, first, map[string]int{in10.ID: 14, in2.ID: 3})
	if again, err := store.ClaimExpiryReminders(ctx, baseTime.Add(time.Hour)); err != nil || len(again) != 0 {
		t.Fatalf("claimed again: %+v, %v", again, err)
	}
	// Eight days on, the first key is inside its last 3 days and the third inside its last 14.
	later, err := store.ClaimExpiryReminders(ctx, baseTime.Add(8*day))
	if err != nil || len(later) != 2 {
		t.Fatalf("eight days on: %+v, %v", later, err)
	}
	checkReminders(t, later, map[string]int{in10.ID: 3, in20.ID: 14})
}

func TestExpiryReminders_ParallelSweepsClaimAKeyOnce(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "rem-race")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	remindable(t, store, "rem-race", 1, baseTime.Add(-300*24*time.Hour), baseTime.Add(10*24*time.Hour))
	var wg sync.WaitGroup
	var mu sync.Mutex
	total := 0
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claimed, err := store.ClaimExpiryReminders(ctx, baseTime)
			if err != nil {
				t.Errorf("claim: %v", err)
			}
			mu.Lock()
			total += len(claimed)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if total != 1 {
		t.Fatalf("8 sweeps claimed the reminder %d times", total)
	}
}

func TestP2cMigration_DownRemovesWhatUpAdded(t *testing.T) {
	down, err := os.ReadFile("../storage/postgres/migrations/000171_ssh_key_email_confirm.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, err := os.ReadFile("../storage/postgres/migrations/000171_ssh_key_email_confirm.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	state := func() (pending, marker, column bool) {
		if err := platform.DB().QueryRowContext(ctx, `SELECT to_regclass('ssh_key_pending') IS NOT NULL, to_regclass('studio_passwordless_users') IS NOT NULL,
			EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'ssh_keys' AND column_name = 'expiry_reminder_stage')`).Scan(&pending, &marker, &column); err != nil {
			t.Fatal(err)
		}
		return pending, marker, column
	}
	if _, err := platform.DB().ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if pending, marker, column := state(); pending || marker || column {
		t.Fatalf("after down: pending %v, marker %v, column %v", pending, marker, column)
	}
	if _, err := platform.DB().ExecContext(ctx, string(up)); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if pending, marker, column := state(); !pending || !marker || !column {
		t.Fatalf("after up: pending %v, marker %v, column %v", pending, marker, column)
	}
}
