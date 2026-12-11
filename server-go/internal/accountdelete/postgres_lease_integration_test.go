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
	if pending, err := w.store.ReleaseScheduling(ctx, claim, ""); err != nil || !pending {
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
	if pending, err := w.store.ReleaseScheduling(ctx, claim, ""); err != nil || pending {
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
	if _, err := w.store.ReleaseScheduling(ctx, stale, ""); err != nil {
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
	if pending, err := w.store.ReleaseScheduling(ctx, stale, projOne); err != nil || pending {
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
	if pending, err := w.store.ReleaseScheduling(ctx, stale, projOne); err != nil || pending {
		t.Fatalf("release: pending %v err %v", pending, err)
	}
	restores, err := w.store.StaleRestores(ctx)
	if err != nil || len(restores) != 1 || len(restores[0].Queued) != 1 || restores[0].Queued[0] != projOne {
		t.Fatalf("restores for the sweep: %+v %v", restores, err)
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
	if _, err := w.store.ReleaseScheduling(ctx, newer, ""); err != nil {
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
	if _, err := w.store.ReleaseScheduling(ctx, older, projOne); err != nil {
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
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, due_at, queued_projects) VALUES ($1, 'pending', 'self', now() + interval '1 hour', ARRAY['proj-one'])`, alice)
	if _, err := w.pg.BeginDeletion(projOne, nil); err == nil {
		t.Fatal("the project sweep claimed a project a deletion that can still be cancelled holds")
	}
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '1 minute' WHERE user_id = $1`, alice)
	if _, err := w.pg.BeginDeletion(projOne, nil); err != nil {
		t.Fatalf("the claim once the deletion is due: %v", err)
	}
}
