//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

// EXC-1134: an account suspended during its 7-day wait is not removed while it is suspended, so the person
// cannot come back under the same address by waiting it out.

func (w *world) suspend(user string) {
	w.t.Helper()
	w.exec(`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ($1, $2, 'abuse')`, user, user+"@example.test")
}

func TestPurge_AnAccountSuspendedDuringItsWaitIsHeldUntilTheSuspensionIsLifted(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.suspend(alice)
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 second' WHERE user_id = $1`, alice)

	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("purge of a suspended account: %v", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice'`) != 1 || w.count(`SELECT count(*) FROM account_deletions WHERE status = 'pending'`) != 1 {
		t.Fatal("the held account or its deletion went")
	}

	w.exec(`DELETE FROM abuse_suspensions WHERE user_id = $1`, alice)
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatalf("purge once lifted: %v", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice'`) != 0 {
		t.Fatal("the account stayed after the suspension was lifted")
	}
}

// waitForALock returns once the operation answering on done is waiting for a row lock.
func (w *world) waitForALock(done <-chan error) {
	w.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for w.count(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) == 0 {
		if time.Now().After(deadline) {
			w.t.Fatal("nothing waited for a lock")
		}
		select {
		case err := <-done:
			w.t.Fatalf("did not wait: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestPurge_AStaffDeletionOfASuspendedAccountGoesOn(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	w.suspend(alice)
	admin := accountdelete.Request{UserID: alice, RequestedBy: "admin-1", Now: baseTime, DueAt: baseTime}
	if _, err := w.store.RequestDeletion(ctx, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = 'u-alice'`) != 0 {
		t.Fatal("the account stayed")
	}
}

// The suspension that commits while the purge waits for the account row still holds it.
func TestPurge_ASuspensionCommittingDuringTheClaimStillHoldsTheAccount(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 second' WHERE user_id = $1`, alice)
	suspending, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = suspending.Rollback() }()
	for _, statement := range []string{
		`UPDATE users SET active = FALSE WHERE id = 'u-alice'`,
		`INSERT INTO abuse_suspensions (user_id, email, reason) VALUES ('u-alice', 'u-alice@example.test', 'abuse')`,
	} {
		if _, err := suspending.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	purged := make(chan error, 1)
	go func() {
		_, err := w.store.PurgeAccount(ctx, alice)
		purged <- err
	}()
	w.waitForALock(purged)
	if err := suspending.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-purged; !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("got %v", err)
	}
}

func TestStuckDeletions_ASuspendedAccountSaysSuspensionIsWhatHoldsIt(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.suspend(alice)
	w.pendingAt(alice, false, "2 days")
	stuck, err := w.store.StuckDeletions(context.Background(), accountdelete.StuckAfter)
	if err != nil || len(stuck) != 1 {
		t.Fatalf("stuck %+v err %v", stuck, err)
	}
	blockers := stuck[0].Blockers
	if len(blockers) != 1 || blockers[0].Kind != accountdelete.BlockerSuspension {
		t.Fatalf("blockers %+v, want the suspension", blockers)
	}
}
