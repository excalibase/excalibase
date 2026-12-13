//go:build integration

package sshkeys_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

func challengeRecord(userID string, n int, at time.Time) sshkeys.ChallengeRecord {
	return sshkeys.ChallengeRecord{Hash: fmt.Sprintf("hash-%s-%04d", userID, n), UserID: userID, Fingerprint: fingerprint(n),
		CreatedAt: at, ExpiresAt: at.Add(domain.SSHKeyChallengeTTL)}
}

func TestChallenge_BurnsOnceAndOnlyForItsUser(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	record := challengeRecord("ch-a", 1, baseTime)
	if err := store.IssueChallenge(ctx, record); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BurnChallenge(ctx, "ch-b", record.Hash, baseTime); !errors.Is(err, sshkeys.ErrNoChallenge) {
		t.Fatalf("another user burned it: %v", err)
	}
	if _, err := store.BurnChallenge(ctx, "ch-a", "hash-unknown", baseTime); !errors.Is(err, sshkeys.ErrNoChallenge) {
		t.Fatalf("an unknown hash: %v", err)
	}

	const parallel = 8
	var wg sync.WaitGroup
	results := make(chan *sshkeys.ChallengeRecord, parallel)
	for n := 0; n < parallel; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := store.BurnChallenge(ctx, "ch-a", record.Hash, baseTime.Add(time.Minute))
			if err == nil {
				results <- got
			} else if !errors.Is(err, sshkeys.ErrNoChallenge) {
				t.Errorf("unexpected error %v", err)
			}
		}()
	}
	wg.Wait()
	close(results)
	if len(results) != 1 {
		t.Fatalf("%d requests burned one challenge; exactly one may", len(results))
	}
	got := <-results
	if got.UserID != "ch-a" || got.Fingerprint != record.Fingerprint || !got.ExpiresAt.Equal(record.ExpiresAt) || got.Hash != record.Hash {
		t.Fatalf("burned = %+v", got)
	}
}

// Burning does not look at the expiry: an expired challenge is spent too, and
// the caller is told when it ran out.
func TestChallenge_AnExpiredOneIsStillBurned(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	record := challengeRecord("ch-exp", 1, baseTime)
	if err := store.IssueChallenge(ctx, record); err != nil {
		t.Fatal(err)
	}
	late := baseTime.Add(time.Hour)
	got, err := store.BurnChallenge(ctx, "ch-exp", record.Hash, late)
	if err != nil || !got.ExpiresAt.Before(late) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := store.BurnChallenge(ctx, "ch-exp", record.Hash, late); !errors.Is(err, sshkeys.ErrNoChallenge) {
		t.Fatalf("second burn: %v", err)
	}
}

func TestChallenge_HourBudgetPerUserHoldsAgainstRaces(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	limits := domain.SSHKeyLimits{MaxActive: 10, AddsPerHour: 3, MaxLifetime: 50}
	store := sshkeys.NewPostgresStore(platform.DB(), limits)

	const parallel = 8
	var wg sync.WaitGroup
	outcomes := make(chan error, parallel)
	for n := 0; n < parallel; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			outcomes <- store.IssueChallenge(ctx, challengeRecord("ch-busy", n, baseTime))
		}(n)
	}
	wg.Wait()
	close(outcomes)
	issued, refused := 0, 0
	for err := range outcomes {
		switch {
		case err == nil:
			issued++
		case errors.Is(err, domain.ErrSSHKeyLimit):
			refused++
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if issued != 3 || refused != 5 {
		t.Fatalf("issued %d, refused %d; the hour budget must hold under parallel requests", issued, refused)
	}

	if err := store.IssueChallenge(ctx, challengeRecord("ch-quiet", 100, baseTime)); err != nil {
		t.Fatalf("one user's budget refused another: %v", err)
	}
	burned := 0
	for n := 0; n < parallel; n++ {
		if _, err := store.BurnChallenge(ctx, "ch-busy", challengeRecord("ch-busy", n, baseTime).Hash, baseTime); err == nil {
			burned++
		}
	}
	if burned != 3 {
		t.Fatalf("burned %d of the 3 issued challenges", burned)
	}
	if err := store.IssueChallenge(ctx, challengeRecord("ch-busy", 200, baseTime.Add(30*time.Minute))); !errors.Is(err, domain.ErrSSHKeyLimit) {
		t.Fatalf("a burned challenge gave its slot back inside the hour: %v", err)
	}
	if err := store.IssueChallenge(ctx, challengeRecord("ch-busy", 201, baseTime.Add(61*time.Minute))); err != nil {
		t.Fatalf("the hour has passed: %v", err)
	}
}

// A challenge is issued whatever the key's state: issuing must not say whether
// a key is registered.
func TestChallenge_IsIssuedForAKeyThatIsAlreadyActive(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	seedUser(t, platform, "ch-owner")
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	if err := store.Create(ctx, newKey(t, "ch-owner", fingerprint(900)), baseTime); err != nil {
		t.Fatal(err)
	}
	record := challengeRecord("ch-squatter", 900, baseTime)
	if err := store.IssueChallenge(ctx, record); err != nil {
		t.Fatalf("issuing for a registered key: %v", err)
	}
}

func TestChallenge_PurgeRemovesOnlyOldRows(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	store := sshkeys.NewPostgresStore(platform.DB(), domain.DefaultSSHKeyLimits())
	old := challengeRecord("ch-purge", 1, baseTime.Add(-3*time.Hour))
	fresh := challengeRecord("ch-purge", 2, baseTime)
	for _, record := range []sshkeys.ChallengeRecord{old, fresh} {
		if err := store.IssueChallenge(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	purged, err := store.PurgeChallenges(ctx, baseTime.Add(-2*time.Hour))
	if err != nil || purged != 1 {
		t.Fatalf("purged %d, %v", purged, err)
	}
	if _, err := store.BurnChallenge(ctx, "ch-purge", old.Hash, baseTime); !errors.Is(err, sshkeys.ErrNoChallenge) {
		t.Fatalf("the old challenge survived the purge: %v", err)
	}
	if _, err := store.BurnChallenge(ctx, "ch-purge", fresh.Hash, baseTime); err != nil {
		t.Fatalf("a fresh challenge was purged: %v", err)
	}
}

func TestChallengeMigration_DownDropsOnlyItsTable(t *testing.T) {
	down, err := os.ReadFile("../storage/postgres/migrations/000170_ssh_key_challenges.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	if _, err := platform.DB().ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("down: %v", err)
	}
	var challenges, keys bool
	if err := platform.DB().QueryRowContext(ctx,
		`SELECT to_regclass('ssh_key_challenges') IS NOT NULL, to_regclass('ssh_keys') IS NOT NULL`).Scan(&challenges, &keys); err != nil {
		t.Fatal(err)
	}
	if challenges || !keys {
		t.Fatalf("after down: challenges table %v, keys table %v", challenges, keys)
	}
	up, err := os.ReadFile("../storage/postgres/migrations/000170_ssh_key_challenges.up.sql")
	if err != nil || !strings.Contains(string(up), "ssh_key_challenges") {
		t.Fatalf("up migration: %v", err)
	}
	if _, err := platform.DB().ExecContext(ctx, string(up)); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
