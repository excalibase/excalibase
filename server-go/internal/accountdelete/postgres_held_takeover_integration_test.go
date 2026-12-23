//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// EXC-1134: what a suspension holds, what staff can still do, and what lifting gives back.

func staffRequest() accountdelete.Request {
	return accountdelete.Request{UserID: alice, RequestedBy: "admin-1", Now: baseTime, DueAt: baseTime}
}

// askedThenSuspended is a holder who asked for the deletion and was suspended during the wait, with one project
// the deletion scheduled and whose date has passed.
func askedThenSuspended(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project("prj-a", orgSolo)
	if _, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = now() - interval '1 hour' WHERE project_id = 'prj-a'`)
	w.exec(`UPDATE account_deletions SET queued_projects = '{prj-a}', due_at = now() - interval '1 hour' WHERE user_id = $1`, alice)
	w.suspend(alice)
	return w
}

func (w *world) claimTeardown() error {
	_, err := w.pg.BeginDeletionIfStatus("prj-a", nil, "PENDING_DELETION")
	return err
}

func (w *world) lift() {
	w.t.Helper()
	if err := postgres.NewAdminConsole(w.db).Unsuspend(context.Background(), alice); err != nil {
		w.t.Fatal(err)
	}
}

func TestHeld_AStaffDeletionTakesOverTheHoldersPendingOne(t *testing.T) {
	w := askedThenSuspended(t)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, staffRequest()); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE requested_by = 'admin-1' AND cancel_hash IS NULL AND 'prj-a' = ANY(scheduled_projects)`) != 1 {
		t.Fatal("the staff deletion did not take over, or lost the project the holder's had scheduled")
	}
	if err := w.claimTeardown(); err != nil {
		t.Fatalf("a staff deletion holds nothing: %v", err)
	}
	if _, err := w.store.RequestDeletion(ctx, staffRequest()); !errors.Is(err, accountdelete.ErrAlreadyPending) {
		t.Fatalf("a second staff deletion: %v", err)
	}
}

func TestHeld_TheProjectsTheAccountDeletionScheduledAreNotTornDown(t *testing.T) {
	w := askedThenSuspended(t)
	if err := w.claimTeardown(); !errors.Is(err, storage.ErrProjectHeldByAccountDeletion) {
		t.Fatalf("teardown of a held account's project: %v", err)
	}
	// One the holder deleted on their own is not the account's, and goes as it did.
	w.exec(`UPDATE account_deletions SET queued_projects = '{}' WHERE user_id = $1`, alice)
	if err := w.claimTeardown(); err != nil {
		t.Fatalf("a project the holder deleted on its own: %v", err)
	}
}

func TestHeld_LiftingAPassedDateGivesSevenDaysToCancel(t *testing.T) {
	w := askedThenSuspended(t)
	ctx := context.Background()
	w.lift()
	if w.count(`SELECT count(*) FROM account_deletions WHERE due_at BETWEEN now() + interval '6 days 23 hours' AND now() + interval '7 days' AND cancel_hash IS NULL`) != 1 {
		t.Fatal("the date did not move, or the old link stayed")
	}
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("purge right after lifting: %v", err)
	}
	if err := w.claimTeardown(); !errors.Is(err, storage.ErrProjectHeldByAccountDeletion) {
		t.Fatalf("teardown inside the new wait: %v", err)
	}

	owed, err := w.store.OwedCancelLinks(ctx)
	if err != nil || len(owed) != 1 || owed[0] != alice {
		t.Fatalf("owed %v %v", owed, err)
	}
	email, due, claimed, err := w.store.ClaimCancelLink(ctx, alice, accountdelete.HashToken("new-link"))
	if err != nil || !claimed || email == "" || due.IsZero() {
		t.Fatalf("claim: %q %v %v %v", email, due, claimed, err)
	}
	if _, _, again, err := w.store.ClaimCancelLink(ctx, alice, accountdelete.HashToken("other")); err != nil || again {
		t.Fatalf("a second copy claimed the same link: %v %v", again, err)
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("new-link"), baseTime); err != nil {
		t.Fatalf("cancel with the new link: %v", err)
	}
}

func TestHeld_LiftingBeforeTheDateOrADeleteNowMovesNothing(t *testing.T) {
	for name, change := range map[string]string{
		"date still ahead": `UPDATE account_deletions SET due_at = now() + interval '2 days'`,
		"delete now":       `UPDATE account_deletions SET delete_now = true, cancel_hash = NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			w := askedThenSuspended(t)
			w.exec(change)
			var before, after string
			read := `SELECT due_at::text || COALESCE(cancel_hash, '-') FROM account_deletions`
			if err := w.db.QueryRow(read).Scan(&before); err != nil {
				t.Fatal(err)
			}
			w.lift()
			if err := w.db.QueryRow(read).Scan(&after); err != nil || before != after {
				t.Fatalf("%q became %q %v", before, after, err)
			}
		})
	}
}

// The sweep that reaches the account while the lift is committing finds the new date, not the passed one.
func TestHeld_APurgeRacingTheLiftDoesNotRemoveTheAccount(t *testing.T) {
	w := askedThenSuspended(t)
	ctx := context.Background()
	lifting, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lifting.Rollback() }()
	if err := postgres.UnsuspendInTx(ctx, lifting, alice); err != nil {
		t.Fatal(err)
	}
	purged := make(chan error, 1)
	go func() {
		_, err := w.store.PurgeAccount(ctx, alice)
		purged <- err
	}()
	w.waitForALock(purged)
	if err := lifting.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-purged; !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("got %v", err)
	}
}
