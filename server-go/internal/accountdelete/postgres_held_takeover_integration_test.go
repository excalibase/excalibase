//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/adminconsole"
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
	w.exec(`UPDATE account_deletions SET queued_projects = '{}', scheduled_projects = '{}' WHERE user_id = $1`, alice)
	if err := w.claimTeardown(); err != nil {
		t.Fatalf("a project the holder deleted on its own: %v", err)
	}
}

func (w *world) owed() []string {
	w.t.Helper()
	owed, err := w.store.OwedCancelLinks(context.Background())
	if err != nil {
		w.t.Fatal(err)
	}
	ids := []string{}
	for _, link := range owed {
		ids = append(ids, link.UserID)
	}
	return ids
}

const sevenDaysAhead = `SELECT count(*) FROM account_deletions WHERE due_at BETWEEN now() + interval '6 days 23 hours' AND now() + interval '7 days 1 minute'`

func TestHeld_LiftingAPassedDateGivesSevenDaysToCancel(t *testing.T) {
	w := askedThenSuspended(t)
	ctx := context.Background()
	w.lift()
	if w.count(sevenDaysAhead+` AND cancel_hash IS NULL`) != 1 {
		t.Fatal("the date did not move, or the old link stayed")
	}
	// Until the mail with the new link is accepted there is no countdown: not even a passed date removes anything.
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 minute'`)
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("purge while the link is owed: %v", err)
	}
	if err := w.claimTeardown(); !errors.Is(err, storage.ErrProjectHeldByAccountDeletion) {
		t.Fatalf("teardown while the link is owed: %v", err)
	}
	owed, err := w.store.OwedCancelLinks(ctx)
	if err != nil || len(owed) != 1 || owed[0].UserID != alice || owed[0].Email == "" {
		t.Fatalf("owed %+v %v", owed, err)
	}
	stuck, err := w.store.StuckDeletions(ctx, accountdelete.StuckAfter)
	if err != nil || len(stuck) != 1 || !stuck[0].LinkOwed || len(stuck[0].Blockers) == 0 || stuck[0].Blockers[0].Kind != accountdelete.BlockerCancelLink {
		t.Fatalf("staff do not see the owed link: %+v %v", stuck, err)
	}
	due := time.Now().Add(accountdelete.GracePeriod)
	if recorded, err := w.store.RecordCancelLink(ctx, alice, accountdelete.HashToken("new-link"), due); err != nil || !recorded {
		t.Fatalf("record: %v %v", recorded, err)
	}
	if w.count(sevenDaysAhead) != 1 || len(w.owed()) != 0 {
		t.Fatal("the seven days did not start with the sent mail")
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("new-link"), baseTime); err != nil {
		t.Fatalf("cancel with the new link: %v", err)
	}
}

func TestHeld_LiftingShortlyBeforeTheDateStillGivesSevenDays(t *testing.T) {
	w := askedThenSuspended(t)
	w.exec(`UPDATE account_deletions SET due_at = now() + interval '1 hour'`)
	w.lift()
	if w.count(sevenDaysAhead) != 1 {
		t.Fatal("less than seven days were left after the lift")
	}
}

func TestHeld_LiftingADeleteNowMovesNothing(t *testing.T) {
	w := askedThenSuspended(t)
	w.exec(`UPDATE account_deletions SET delete_now = true, cancel_hash = NULL`)
	var before, after string
	read := `SELECT due_at::text || COALESCE(cancel_hash, '-') FROM account_deletions`
	if err := w.db.QueryRow(read).Scan(&before); err != nil {
		t.Fatal(err)
	}
	w.lift()
	if err := w.db.QueryRow(read).Scan(&after); err != nil || before != after {
		t.Fatalf("%q became %q %v", before, after, err)
	}
	if len(w.owed()) != 0 {
		t.Fatal("a delete-now has no link to mail")
	}
}

// A delete-now is carried out at once, whether or not a suspension came in between.
func TestHeld_ADeleteNowGoesOnWhileSuspended(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project("prj-a", orgSolo)
	req := selfRequest(baseTime)
	req.DeleteNow, req.CancelHash = true, ""
	if _, err := w.store.RequestDeletion(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	w.suspend(alice)
	if _, err := w.pg.BeginDeletionIfStatus("prj-a", nil, "ACTIVE"); err != nil {
		t.Fatalf("teardown of a delete-now: %v", err)
	}
	w.exec(`DELETE FROM database_instances WHERE project_id = 'prj-a'`)
	w.exec(`DELETE FROM projects WHERE org_id = $1`, orgSolo)
	if _, err := w.store.PurgeAccount(context.Background(), alice); err != nil {
		t.Fatalf("purge of a delete-now: %v", err)
	}
}

// askedDaysAgo dates the request back, the clock the deadline is counted by.
func (w *world) askedDaysAgo(days int) {
	w.exec(`UPDATE account_deletions SET requested_at = now() - make_interval(days => $1)`, days)
}

func (w *world) expire() []string {
	w.t.Helper()
	expired, err := w.store.ExpireHolds(context.Background(), accountdelete.PersonalDataDeadline)
	if err != nil {
		w.t.Fatal(err)
	}
	return expired
}

func TestHeld_OnDay19TheAccountIsStillHeld(t *testing.T) {
	w := askedThenSuspended(t)
	w.askedDaysAgo(19)
	if expired := w.expire(); len(expired) != 0 {
		t.Fatalf("expired %v on day 19", expired)
	}
	if err := w.claimTeardown(); !errors.Is(err, storage.ErrProjectHeldByAccountDeletion) {
		t.Fatalf("teardown on day 19: %v", err)
	}
	if _, err := w.store.PurgeAccount(context.Background(), alice); !errors.Is(err, accountdelete.ErrSuspended) {
		t.Fatalf("purge on day 19: %v", err)
	}
}

func TestHeld_OnDay20TheAccountGoesAlthoughSuspended(t *testing.T) {
	w := askedThenSuspended(t)
	w.askedDaysAgo(20)
	if expired := w.expire(); len(expired) != 1 || expired[0] != alice {
		t.Fatalf("expired %v", expired)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE delete_now AND cancel_hash IS NULL AND due_at <= now() AND scheduled_projects = '{prj-a}'`) != 1 {
		t.Fatal("not a delete-now of its projects, which is what removes their backups too")
	}
	if err := w.claimTeardown(); err != nil {
		t.Fatalf("teardown on day 20: %v", err)
	}
	w.exec(`DELETE FROM database_instances WHERE project_id = 'prj-a'`)
	w.exec(`DELETE FROM projects WHERE org_id = $1`, orgSolo)
	if _, err := w.store.PurgeAccount(context.Background(), alice); err != nil {
		t.Fatalf("purge on day 20: %v", err)
	}
	if w.count(`SELECT count(*) FROM users WHERE id = $1`, alice) != 0 {
		t.Fatal("the account is still there")
	}
}

func TestHeld_LiftingOnDay15GivesWhatIsLeft(t *testing.T) {
	w := askedThenSuspended(t)
	w.askedDaysAgo(15)
	w.lift()
	if w.count(`SELECT count(*) FROM account_deletions WHERE due_at BETWEEN now() + interval '4 days 23 hours' AND now() + interval '5 days 1 minute' AND cancel_hash IS NULL`) != 1 {
		t.Fatal("not the five days left")
	}
	if recorded, err := w.store.RecordCancelLink(context.Background(), alice, "h", time.Now().Add(accountdelete.GracePeriod)); err != nil || !recorded {
		t.Fatalf("record %v %v", recorded, err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE due_at <= requested_at + interval '20 days'`) != 1 {
		t.Fatal("the sent link reached past day 20")
	}
}

// After the address is made unreadable (day 9) no mail can carry a new link: the first one stays the one that works.
func TestHeld_LiftingWithAnUnreadableAddressKeepsTheFirstLink(t *testing.T) {
	w := askedThenSuspended(t)
	w.askedDaysAgo(12)
	w.exec(`UPDATE users SET email = 'ehash1:abc' WHERE id = $1`, alice)
	w.lift()
	if _, err := w.store.CancelDeletion(context.Background(), accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatalf("cancel with the first link: %v", err)
	}
}

func TestHeld_AStaffDeletionDoesNotReplaceTheOneOfAnAccountThatIsNotSuspended(t *testing.T) {
	w := askedThenSuspended(t)
	w.lift()
	w.exec(`UPDATE account_deletions SET cancel_hash = 'holders-link'`)
	if _, err := w.store.RequestDeletion(context.Background(), staffRequest()); !errors.Is(err, accountdelete.ErrAlreadyPending) {
		t.Fatalf("got %v", err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE requested_by = 'self' AND cancel_hash = 'holders-link'`) != 1 {
		t.Fatal("the holder's link is gone")
	}
}

// Held deletions are read apart, so however long they are held they push no newer stuck one out of the list.
func TestStuckDeletions_HeldOnesDoNotFillTheList(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.suspend(alice)
	w.pendingAt(alice, false, "9 days")
	w.user(bob, "user")
	w.pendingAt(bob, false, "2 days")
	w.store.SetStuckLimit(1)
	if got := w.stuckIDs(accountdelete.StuckAfter); len(got) != 2 {
		t.Fatalf("listed %v, want the held one and the newer one", got)
	}
}

// An account removed while the suspend was being made gets no suspension record, and staff are told.
func TestSuspendingAnAccountThatIsGoneFails(t *testing.T) {
	w := newWorld(t)
	err := postgres.NewAdminConsole(w.db).Suspend(context.Background(), adminconsole.Suspension{UserID: "u-gone", Email: "gone@example.test", Reason: "abuse", At: baseTime}, nil)
	if !errors.Is(err, adminconsole.ErrUserNotFound) || w.count(`SELECT count(*) FROM abuse_suspensions`) != 0 {
		t.Fatalf("got %v", err)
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

// The suspension mail is written from what the lookup says about the account's own deletion.
func TestSuspendingKnowsWhenADeletingAccountGoes(t *testing.T) {
	w := askedThenSuspended(t)
	console := postgres.NewAdminConsole(w.db)
	user, err := console.FindUser(context.Background(), alice)
	if err != nil || user.DeletingNow || user.DeletionOn == nil || w.count(`SELECT count(*) FROM account_deletions WHERE requested_at + interval '20 days' = $1`, *user.DeletionOn) != 1 {
		t.Fatalf("waiting: %+v %v", user, err)
	}
	w.exec(`UPDATE account_deletions SET delete_now = true`)
	if user, err = console.FindUser(context.Background(), alice); err != nil || !user.DeletingNow || user.DeletionOn != nil {
		t.Fatalf("delete-now: %+v %v", user, err)
	}
}
