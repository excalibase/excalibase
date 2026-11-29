//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func mfaStore(t *testing.T) (*Store, string) {
	t.Helper()
	store := testStore(t)
	user := &domain.User{ID: "u-mfa", Username: "mfa", Email: "mfa@example.test", PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(context.Background(), user); err != nil {
		t.Fatal(err)
	}
	return store, user.ID
}

func TestStudioMFAEnrolmentIsPendingUntilConfirmed(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	now := time.Now()

	if m, err := store.StudioMFA(ctx, id); err != nil || m != nil {
		t.Fatalf("a fresh account has no factor: %v %v", m, err)
	}
	if err := store.ConfirmStudioMFA(ctx, id, 5, []string{"h1"}, now); !errors.Is(err, storage.ErrStudioMFANotPending) {
		t.Fatalf("confirm without begin: %v", err)
	}
	if err := store.BeginStudioMFA(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := store.BeginStudioMFA(ctx, id); err != nil {
		t.Fatalf("restarting a pending enrolment is allowed: %v", err)
	}
	if m, _ := store.StudioMFA(ctx, id); m == nil || m.Enrolled() {
		t.Fatalf("a pending enrolment must not count as enrolled: %+v", m)
	}
	if err := store.ConfirmStudioMFA(ctx, id, 5, []string{"h1", "h2"}, now); err != nil {
		t.Fatal(err)
	}
	m, _ := store.StudioMFA(ctx, id)
	if !m.Enrolled() || m.LastStep != 5 {
		t.Fatalf("after confirm: %+v", m)
	}
	if err := store.BeginStudioMFA(ctx, id); !errors.Is(err, storage.ErrStudioMFAEnrolled) {
		t.Fatalf("begin on an enrolled account: %v", err)
	}
	if err := store.ConfirmStudioMFA(ctx, id, 6, []string{"h3"}, now); !errors.Is(err, storage.ErrStudioMFANotPending) {
		t.Fatalf("a second confirm must not replace the recovery codes: %v", err)
	}
}

func TestStudioMFAStepAndRecoveryCodesAreSingleUse(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	now := time.Now()
	_ = store.BeginStudioMFA(ctx, id)
	if err := store.ConfirmStudioMFA(ctx, id, 10, []string{"h1", "h2"}, now); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		step int64
		want bool
	}{{10, false}, {9, false}, {11, true}, {11, false}, {12, true}} {
		if got, err := store.UseStudioMFAStep(ctx, id, c.step); err != nil || got != c.want {
			t.Fatalf("step %d: got %v err %v, want %v", c.step, got, err, c.want)
		}
	}
	if ok, _ := store.UseStudioRecoveryCode(ctx, id, "h1", now); !ok {
		t.Fatal("a stored code must work once")
	}
	if ok, _ := store.UseStudioRecoveryCode(ctx, id, "h1", now); ok {
		t.Fatal("a spent code must not work again")
	}
	if ok, _ := store.UseStudioRecoveryCode(ctx, id, "nope", now); ok {
		t.Fatal("an unknown code must not work")
	}
}

func TestStudioMFALocksAtTheLimitAndClears(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	now := time.Now()
	_ = store.BeginStudioMFA(ctx, id)
	_ = store.ConfirmStudioMFA(ctx, id, 1, nil, now)

	for i := 1; i <= 3; i++ {
		m, err := store.RecordStudioMFAFailure(ctx, id, now, 3, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if locked := m.LockedAt(now); locked != (i == 3) {
			t.Fatalf("failure %d: locked=%v", i, locked)
		}
	}
	if m, _ := store.StudioMFA(ctx, id); !m.LockedAt(now) || m.LockedAt(now.Add(2*time.Minute)) {
		t.Fatalf("lock must hold for the minute only: %+v", m)
	}
	if err := store.ClearStudioMFAFailures(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, _ := store.StudioMFA(ctx, id); m.Failures != 0 || m.LockedAt(now) {
		t.Fatalf("clear must reset: %+v", m)
	}
}

func TestStudioMFAChallengeIsSingleUseShortLivedAndBurnsOnFailures(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	now := time.Now()

	if err := store.CreateStudioMFAChallenge(ctx, "c1", id, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if user, err := store.StudioMFAChallengeUser(ctx, "c1", now); err != nil || user != id {
		t.Fatalf("live challenge: %q %v", user, err)
	}
	if _, err := store.StudioMFAChallengeUser(ctx, "c1", now.Add(2*time.Minute)); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("expired: %v", err)
	}
	if _, err := store.StudioMFAChallengeUser(ctx, "unknown", now); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("unknown: %v", err)
	}
	if user, err := store.ConsumeStudioMFAChallenge(ctx, "c1", now); err != nil || user != id {
		t.Fatalf("consume: %q %v", user, err)
	}
	if _, err := store.ConsumeStudioMFAChallenge(ctx, "c1", now); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("second consume: %v", err)
	}

	_ = store.CreateStudioMFAChallenge(ctx, "c2", id, now.Add(time.Minute))
	for i := 0; i < 3; i++ {
		_ = store.FailStudioMFAChallenge(ctx, "c2", 3)
	}
	if _, err := store.StudioMFAChallengeUser(ctx, "c2", now); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("a challenge out of attempts must be spent: %v", err)
	}
}

func TestStudioMFARemoveDropsEverythingAndIsIdempotent(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	now := time.Now()
	_ = store.BeginStudioMFA(ctx, id)
	_ = store.ConfirmStudioMFA(ctx, id, 1, []string{"h1"}, now)
	_ = store.CreateStudioMFAChallenge(ctx, "c1", id, now.Add(time.Minute))

	for i := 0; i < 2; i++ {
		if err := store.RemoveStudioMFA(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if m, _ := store.StudioMFA(ctx, id); m != nil {
		t.Fatalf("factor survived: %+v", m)
	}
	if ok, _ := store.UseStudioRecoveryCode(ctx, id, "h1", now); ok {
		t.Fatal("recovery code survived")
	}
	if _, err := store.StudioMFAChallengeUser(ctx, "c1", now); err == nil {
		t.Fatal("challenge survived")
	}
}

func TestStudioMFADeletingTheUserDeletesTheFactor(t *testing.T) {
	store, id := mfaStore(t)
	ctx := context.Background()
	_ = store.BeginStudioMFA(ctx, id)
	if err := store.DeleteUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, _ := store.StudioMFA(ctx, id); m != nil {
		t.Fatalf("factor of a deleted user survived: %+v", m)
	}
}
