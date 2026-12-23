//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

const expireLeaseSQL = `UPDATE account_deletions SET busy_until = now() - interval '1 second' WHERE user_id = $1`

// A schedule leases the pending deletion: a second schedule and a cancel wait it out, the cancel answering busy
// with its token unspent; once the cancel is through, no schedule is leased.
func TestPostgres_SchedulingLeaseMakesACancelWait(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if claim, err := w.store.ClaimScheduling(ctx, alice); err != nil || claim != nil {
		t.Fatalf("claim with no deletion: %+v %v", claim, err)
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	claim, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || claim == nil {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	if other, err := w.store.ClaimScheduling(ctx, alice); err != nil || other != nil {
		t.Fatalf("a second schedule under the lease: %+v %v", other, err)
	}
	if err := w.store.SetQueued(ctx, claim, projSolo, true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); !errors.Is(err, accountdelete.ErrBusy) {
		t.Fatalf("cancel under the lease: %v", err)
	}
	if pending, err := w.store.ReleaseScheduling(ctx, claim, accountdelete.Queued{}); err != nil || !pending {
		t.Fatalf("release: pending %v err %v", pending, err)
	}
	cancelled, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime)
	if err != nil || len(cancelled.Queued) != 1 || cancelled.Queued[0] != projSolo {
		t.Fatalf("cancel after the lease: %+v %v", cancelled, err)
	}
	if again, err := w.store.ClaimScheduling(ctx, alice); err != nil || again != nil {
		t.Fatalf("claim after the cancel: %+v %v", again, err)
	}
}

// A lease that ran out lets the cancel through; the schedule's release then reports nothing pending, so the
// schedule takes back what it queued.
func TestPostgres_ExpiredLeaseLetsTheCancelThrough(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	claim, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || claim == nil {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	w.exec(expireLeaseSQL, alice)
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatalf("cancel past the lease: %v", err)
	}
	if pending, err := w.store.ReleaseScheduling(ctx, claim, accountdelete.Queued{}); err != nil || pending {
		t.Fatalf("release after the cancel: pending %v err %v", pending, err)
	}
}

// A schedule that did not act takes the project back off the queued list.
func TestPostgres_SetQueuedTakesAProjectBack(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	claim, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || claim == nil {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	for _, step := range []struct {
		project string
		queued  bool
	}{{projOne, true}, {projTwo, true}, {projOne, true}, {projOne, false}} {
		if err := w.store.SetQueued(ctx, claim, step.project, step.queued); err != nil {
			t.Fatal(err)
		}
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE queued_projects = ARRAY['proj-two']`) != 1 {
		t.Fatal("queued list is not exactly the project left queued")
	}
}

// A cancel keeps the deletion restoring: a request is refused until the restore ends. A restore whose cancel
// stopped part way is claimed by the sweep once its lease runs out, and not before.
func TestPostgres_RestoreRefusesARequestUntilFinished(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); !errors.Is(err, accountdelete.ErrRestoring) {
		t.Fatalf("request during the restore: %v", err)
	}
	if preview, err := w.store.DeletionHoldings(ctx, alice); err != nil || !preview.Restoring {
		t.Fatalf("preview during the restore: %+v %v", preview, err)
	}
	if stale, err := w.store.StaleRestores(ctx); err != nil || len(stale) != 0 {
		t.Fatalf("a restore under its lease was claimed: %+v %v", stale, err)
	}
	w.exec(expireLeaseSQL, alice)
	stale, err := w.store.StaleRestores(ctx)
	if err != nil || len(stale) != 1 || stale[0].UserID != alice {
		t.Fatalf("stale restores: %+v %v", stale, err)
	}
	if again, err := w.store.StaleRestores(ctx); err != nil || len(again) != 0 {
		t.Fatalf("a claimed restore was claimed again: %+v %v", again, err)
	}
	if ended, err := w.store.EndRestore(ctx, alice, nil); err != nil || !ended {
		t.Fatalf("end the restore: %v %v", ended, err)
	}
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatalf("request after the restore: %v", err)
	}
}

// A schedule that outlived its lease must not end the lease another schedule took since.
func TestPostgres_StaleReleaseKeepsTheNewLease(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	stale, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || stale == nil {
		t.Fatalf("claim: %+v %v", stale, err)
	}
	w.exec(expireLeaseSQL, alice)
	live, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || live == nil {
		t.Fatalf("claim of the expired lease: %+v %v", live, err)
	}
	if _, err := w.store.ReleaseScheduling(ctx, stale, accountdelete.Queued{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); !errors.Is(err, accountdelete.ErrBusy) {
		t.Fatalf("cancel under the live lease after a stale release: %v", err)
	}
}

// A schedule that outlived its lease keeps the cancelled deletion's restore open: the account takes no new
// request, and the project it queued goes to the restore, until its release.
func TestPostgres_RestoreStaysOpenUntilTheStaleScheduleReleases(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	stale, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || stale == nil {
		t.Fatalf("claim: %+v %v", stale, err)
	}
	w.exec(expireLeaseSQL, alice)
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatal(err)
	}
	if ended, err := w.store.EndRestore(ctx, alice, nil); err != nil || ended {
		t.Fatalf("the restore ended while the schedule may still run: %v %v", ended, err)
	}
	later := selfRequest(baseTime.Add(time.Hour))
	later.CancelHash = accountdelete.HashToken("later-token")
	if _, err := w.store.RequestDeletion(ctx, later); !errors.Is(err, accountdelete.ErrRestoring) {
		t.Fatalf("a request while the schedule may still run: %v", err)
	}
	if pending, err := w.store.ReleaseScheduling(ctx, stale, accountdelete.Queued{ProjectID: projOne}); err != nil || pending {
		t.Fatalf("release: pending %v err %v", pending, err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE status = 'restoring' AND queued_projects = ARRAY['proj-one'] AND busy_token IS NULL`) != 1 {
		t.Fatal("the project the schedule queued did not go to the restore")
	}
	if ended, err := w.store.EndRestore(ctx, alice, []string{projOne}); err != nil || !ended {
		t.Fatalf("end once the project is back: %v %v", ended, err)
	}
	if _, err := w.store.RequestDeletion(ctx, later); err != nil {
		t.Fatalf("a request once the restore ended: %v", err)
	}
}

// A schedule whose deletion's restore already ended opens it again with the project it queued, so the sweep
// brings it back like any other.
func TestPostgres_ReleaseAfterTheRestoreEndedOpensItAgain(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	stale, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || stale == nil {
		t.Fatalf("claim: %+v %v", stale, err)
	}
	w.exec(`DELETE FROM account_deletions WHERE user_id = $1`, alice)
	due := time.Now().Add(accountdelete.GracePeriod).UTC().Truncate(time.Microsecond)
	if pending, err := w.store.ReleaseScheduling(ctx, stale, accountdelete.Queued{ProjectID: projOne, DueAt: &due}); err != nil || pending {
		t.Fatalf("release: pending %v err %v", pending, err)
	}
	restores, err := w.store.StaleRestores(ctx)
	if err != nil || len(restores) != 1 || len(restores[0].Queued) != 1 || restores[0].Queued[0] != projOne {
		t.Fatalf("restores for the sweep: %+v %v", restores, err)
	}
	if got := restores[0].RestoreDue[projOne]; !got.Equal(due) {
		t.Fatalf("due %v, want the schedule's %v: the retry would cancel no date", got, due)
	}
}

// An older schedule outlives a newer one: the newer release frees the restore, which ends while the older one
// still stops its project, and the account asks again. The project the older schedule stopped goes to the new
// deletion, so a cancel of that one brings it back.
func TestPostgres_OlderScheduleOutlivingANewerOneHandsItsProjectOn(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	older, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || older == nil {
		t.Fatalf("claim: %+v %v", older, err)
	}
	if err := w.store.SetQueued(ctx, older, projOne, true); err != nil {
		t.Fatal(err)
	}
	w.exec(expireLeaseSQL, alice)
	newer, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || newer == nil {
		t.Fatalf("claim of the expired lease: %+v %v", newer, err)
	}
	if _, err := w.store.ReleaseScheduling(ctx, newer, accountdelete.Queued{}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime); err != nil {
		t.Fatal(err)
	}
	// The cancel found the project still live, so it settled it.
	if _, err := w.store.EndRestore(ctx, alice, []string{projOne}); err != nil {
		t.Fatal(err)
	}
	later := selfRequest(baseTime.Add(time.Hour))
	later.CancelHash = accountdelete.HashToken("later-token")
	if _, err := w.store.RequestDeletion(ctx, later); err != nil && !errors.Is(err, accountdelete.ErrRestoring) {
		t.Fatal(err)
	}
	if _, err := w.store.ReleaseScheduling(ctx, older, accountdelete.Queued{ProjectID: projOne}); err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM account_deletions WHERE 'proj-one' = ANY(queued_projects)`) != 1 {
		t.Fatal("the project the older schedule stopped belongs to no deletion: no cancel would bring it back")
	}
}

// A project handed to a later pending deletion waits for that deletion's schedule: the project sweep does not
// delete it on its own earlier date while the later deletion can still be cancelled.
func TestPostgres_ProjectOnALaterDeletionWaitsForItsSchedule(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project(projOne, orgSolo)
	w.exec(`UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = now() - interval '1 minute' WHERE project_id = $1`, projOne)
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, due_at, queued_projects, cancel_hash) VALUES ($1, 'pending', 'self', now() + interval '1 hour', ARRAY['proj-one'], 'hash')`, alice)
	if _, err := w.pg.BeginDeletion(projOne, nil); err == nil {
		t.Fatal("the project sweep claimed a project a deletion that can still be cancelled holds")
	}
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 minute' WHERE user_id = $1`, alice)
	if _, err := w.pg.BeginDeletion(projOne, nil); err != nil {
		t.Fatalf("the claim once the deletion is due: %v", err)
	}
}

// The schedule records the due date it set on its own deletion, and a cancel restores that date only. A queued
// project pending deletion with no recorded date (its schedule died before its release) keeps the date it has at
// the cancel, when the account was still off.
func TestPostgres_CancelCarriesTheDueDatesTheDeletionSet(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	w.org(orgSolo, alice, nil)
	w.project(projOne, orgSolo)
	w.project(projTwo, orgSolo)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	claim, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || claim == nil {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	scheduledDue := time.Now().Add(accountdelete.GracePeriod).UTC().Truncate(time.Microsecond)
	if err := w.store.SetQueued(ctx, claim, projOne, true); err != nil {
		t.Fatal(err)
	}
	if pending, err := w.store.ReleaseScheduling(ctx, claim, accountdelete.Queued{ProjectID: projOne, DueAt: &scheduledDue}); err != nil || !pending {
		t.Fatalf("release: %v %v", pending, err)
	}
	// projTwo's schedule stopped it and died before its release.
	died, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || died == nil {
		t.Fatalf("claim: %+v %v", died, err)
	}
	if err := w.store.SetQueued(ctx, died, projTwo, true); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE database_instances SET status = 'PENDING_DELETION', deletion_due_at = now() + interval '7 days' WHERE project_id = $1`, projTwo)
	w.exec(expireLeaseSQL, alice)
	cancelled, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cancelled.RestoreDue[projOne]; !ok || !got.Equal(scheduledDue) {
		t.Fatalf("due of %s: %v %v, want the schedule's %v", projOne, got, ok, scheduledDue)
	}
	var atCancel time.Time
	if err := w.db.QueryRow(`SELECT deletion_due_at FROM database_instances WHERE project_id = $1`, projTwo).Scan(&atCancel); err != nil {
		t.Fatal(err)
	}
	if got, ok := cancelled.RestoreDue[projTwo]; !ok || !got.Equal(atCancel) {
		t.Fatalf("due of %s: %v %v, want its date at the cancel %v", projTwo, got, ok, atCancel)
	}
}

// A cancel answers, for a project with no recorded date, until when a deletion is the account deletion's: when
// its last schedule could still mark one, two leases after it was claimed, or the cancel itself if later. A
// released schedule keeps that claim time.
func TestPostgres_CancelAnswersWhenTheSchedulesEnd(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	claim, err := w.store.ClaimScheduling(ctx, alice)
	if err != nil || claim == nil {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	if _, err := w.store.ReleaseScheduling(ctx, claim, accountdelete.Queued{}); err != nil {
		t.Fatal(err)
	}
	var claimedAt time.Time
	if err := w.db.QueryRow(`SELECT busy_since FROM account_deletions WHERE user_id = $1`, alice).Scan(&claimedAt); err != nil {
		t.Fatalf("the release dropped the claim time: %v", err)
	}
	cancelled, err := w.store.CancelDeletion(ctx, accountdelete.HashToken("cancel-token"), baseTime)
	if err != nil {
		t.Fatal(err)
	}
	if !cancelled.UnrecordedBefore.Equal(claimedAt.Add(2 * accountdelete.DefaultLease)) {
		t.Fatalf("unrecorded deletions before %v, want two leases after the claim %v", cancelled.UnrecordedBefore, claimedAt)
	}
	w.exec(`UPDATE account_deletions SET busy_since = now() - interval '3 hours', busy_until = now() - interval '1 second' WHERE user_id = $1`, alice)
	stale, err := w.store.StaleRestores(ctx)
	if err != nil || len(stale) != 1 {
		t.Fatalf("stale %+v %v", stale, err)
	}
	var restoredAt time.Time
	if err := w.db.QueryRow(`SELECT restored_at FROM account_deletions WHERE user_id = $1`, alice).Scan(&restoredAt); err != nil {
		t.Fatal(err)
	}
	if !stale[0].UnrecordedBefore.Equal(restoredAt) {
		t.Fatalf("unrecorded deletions before %v, want the cancel's time %v once the schedules ended before it", stale[0].UnrecordedBefore, restoredAt)
	}
}

// The purge reads the database's clock, the one the cancel and the project sweep read: an app clock past the
// due date does not end the grace early.
func TestPostgres_PurgeWaitsForTheDatabaseClock(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrNotDue) {
		t.Fatalf("purge before the database's due date: %v", err)
	}
	w.exec(dueNowSQL, alice)
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatalf("purge once due: %v", err)
	}
}

func TestPostgres_AdminPurgeDoesNotWaitForAClockAhead(t *testing.T) {
	w := newWorld(t)
	w.user(alice, "user")
	ctx := context.Background()
	aheadOfTheDatabase := time.Now().Add(time.Minute)
	admin := accountdelete.Request{UserID: alice, RequestedBy: "admin-1", Now: aheadOfTheDatabase, DueAt: aheadOfTheDatabase}
	if _, err := w.store.RequestDeletion(ctx, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatalf("an admin delete waited for its app-clock due date: %v", err)
	}
}
