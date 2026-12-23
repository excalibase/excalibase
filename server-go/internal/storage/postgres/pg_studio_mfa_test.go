//go:build integration

package postgres

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func mfaStore(t *testing.T) (*Store, string) {
	t.Helper()
	store := testStore(t)
	user := &domain.User{ID: "u-mfa", Username: "mfa", Email: "mfa@example.test", PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatal(err)
	}
	return store, user.ID
}

func TestStudioMFAEnrolmentIsPendingUntilConfirmed(t *testing.T) {
	store, id := mfaStore(t)
	ctx := credgen.Unchecked(context.Background())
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
	ctx := credgen.Unchecked(context.Background())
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

func TestStudioMFAReservesGuessesAtomicallyAndLocksAtTheLimit(t *testing.T) {
	store, id := mfaStore(t)
	ctx := credgen.Unchecked(context.Background())
	now := time.Now()
	_ = store.BeginStudioMFA(ctx, id)
	_ = store.ConfirmStudioMFA(ctx, id, 1, nil, now)

	if m, err := store.ReserveStudioMFAAttempt(ctx, "nobody", now, 3, time.Minute); m != nil || err != nil {
		t.Fatalf("no factor: %v %v", m, err)
	}
	for i := 1; i <= 3; i++ {
		m, err := store.ReserveStudioMFAAttempt(ctx, id, now, 3, time.Minute)
		if err != nil {
			t.Fatalf("guess %d: %v", i, err)
		}
		if m.LockedAt(now) != (i == 3) {
			t.Fatalf("guess %d: locked=%v", i, m.LockedAt(now))
		}
	}
	if _, err := store.ReserveStudioMFAAttempt(ctx, id, now, 3, time.Minute); !errors.Is(err, storage.ErrStudioMFALocked) {
		t.Fatalf("a locked factor must refuse before any code is checked: %v", err)
	}
	later := now.Add(2 * time.Minute)
	if m, err := store.ReserveStudioMFAAttempt(ctx, id, later, 3, time.Minute); err != nil || m.Failures != 1 || m.LockedAt(later) {
		t.Fatalf("after the lock ran out the count starts again: %+v %v", m, err)
	}
	if err := store.ClearStudioMFAFailures(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, _ := store.StudioMFA(ctx, id); m.Failures != 0 || m.LockedAt(now) {
		t.Fatalf("clear must reset: %+v", m)
	}
}

func TestStudioMFAParallelGuessesNeverExceedTheLimit(t *testing.T) {
	store, id := mfaStore(t)
	ctx := credgen.Unchecked(context.Background())
	now := time.Now()
	_ = store.BeginStudioMFA(ctx, id)
	_ = store.ConfirmStudioMFA(ctx, id, 1, nil, now)
	_ = store.CreateStudioMFAChallenge(ctx, "race", id, now.Add(time.Minute))

	const parallel, limit = 40, 5
	var wg sync.WaitGroup
	var accounts, tokens atomic.Int32
	for i := 0; i < parallel; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.ReserveStudioMFAAttempt(ctx, id, now, limit, time.Minute); err == nil {
				accounts.Add(1)
			}
			if _, err := store.ReserveStudioMFAChallengeAttempt(ctx, "race", now, limit); err == nil {
				tokens.Add(1)
			}
		}()
	}
	wg.Wait()
	if accounts.Load() != limit || tokens.Load() != limit {
		t.Fatalf("%d account guesses and %d token guesses were let through, want %d each", accounts.Load(), tokens.Load(), limit)
	}
}

func TestStudioMFAChallengeIsSingleUseShortLivedAndBurnsOnFailures(t *testing.T) {
	store, id := mfaStore(t)
	ctx := credgen.Unchecked(context.Background())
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
		if user, err := store.ReserveStudioMFAChallengeAttempt(ctx, "c2", now, 3); err != nil || user != id {
			t.Fatalf("attempt %d: %q %v", i, user, err)
		}
	}
	if _, err := store.ReserveStudioMFAChallengeAttempt(ctx, "c2", now, 3); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("a challenge out of attempts must refuse: %v", err)
	}
	if _, err := store.ReserveStudioMFAChallengeAttempt(ctx, "c2", now.Add(2*time.Minute), 9); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("an expired challenge must refuse: %v", err)
	}
}

func TestStudioMFARemoveDropsEverythingAndIsIdempotent(t *testing.T) {
	store, id := mfaStore(t)
	ctx := credgen.Unchecked(context.Background())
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
	ctx := credgen.Unchecked(context.Background())
	_ = store.BeginStudioMFA(ctx, id)
	if err := store.DeleteUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, _ := store.StudioMFA(ctx, id); m != nil {
		t.Fatalf("factor of a deleted user survived: %+v", m)
	}
}

func TestStudioMFADropEndsOneAccountsHalfDoneSignIns(t *testing.T) {
	store, id := mfaStore(t)
	ctx := credgen.Unchecked(context.Background())
	other := &domain.User{ID: "u-mfa-other", Username: "mfa-other", Email: "mfa-other@example.test", PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(ctx, other); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for token, user := range map[string]string{"mine": id, "theirs": other.ID} {
		if err := store.CreateStudioMFAChallenge(ctx, token, user, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	if err := store.DropStudioMFAChallenges(ctx, id); err != nil {
		t.Fatal(err)
	}

	if _, err := store.StudioMFAChallengeUser(ctx, "mine", now); !errors.Is(err, storage.ErrStudioMFAChallengeInvalid) {
		t.Fatalf("the dropped sign-in still works: %v", err)
	}
	if user, err := store.StudioMFAChallengeUser(ctx, "theirs", now); err != nil || user != other.ID {
		t.Fatalf("another account's sign-in was ended: %q %v", user, err)
	}
}
