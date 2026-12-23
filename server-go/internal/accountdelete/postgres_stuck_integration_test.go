//go:build integration

package accountdelete_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
)

// pendingAt records alice's deletion as pending, asked and due the given time ago, by the database's clock.
func (w *world) pendingAt(user string, deleteNow bool, ago string) {
	w.t.Helper()
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, delete_now, cancel_hash)
		VALUES ($1, 'pending', 'self', now() - $2::interval, now() - $2::interval, $3, CASE WHEN $3 THEN NULL ELSE 'hash-' || $1 END)`, user, ago, deleteNow)
}

func (w *world) stuckIDs(after time.Duration) []string {
	w.t.Helper()
	stuck, err := w.store.StuckDeletions(context.Background(), after)
	if err != nil {
		w.t.Fatal(err)
	}
	ids := []string{}
	for _, s := range stuck {
		ids = append(ids, s.UserID)
	}
	return ids
}

func TestStuckDeletions_ListsOnlyPendingMoreThanADayPastDueWithWhatBlocksThem(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	w.exec(`UPDATE database_instances SET project_name = 'Shop', status = 'FAILED', failure_reason = 'namespace stuck terminating' WHERE project_id = $1`, projSolo)
	w.pendingAt(alice, true, "30 hours")
	w.pendingAt(bob, false, "23 hours")
	w.pendingAt(carol, false, "26 hours")
	stuck, err := w.store.StuckDeletions(context.Background(), accountdelete.StuckAfter)
	if err != nil {
		t.Fatal(err)
	}
	if len(stuck) != 2 || stuck[0].UserID != alice || stuck[1].UserID != carol {
		t.Fatalf("stuck %+v, want alice (30 h) then carol (26 h) and not bob (23 h)", stuck)
	}
	got := stuck[0]
	if !got.DeleteNow || got.Email != alice+"@example.test" || got.Notified {
		t.Fatalf("alice's row %+v", got)
	}
	if got.PastDue < 30*time.Hour || got.PastDue > 31*time.Hour || got.Age < 30*time.Hour || got.Age > 31*time.Hour {
		t.Fatalf("ages %v and %v, want about 30 hours by the database's clock", got.PastDue, got.Age)
	}
	want := accountdelete.Blocker{Kind: accountdelete.BlockerProject, ProjectID: projSolo, ProjectName: "Shop", OrgID: orgSolo, OrgName: orgSolo,
		Status: "FAILED", Failure: "namespace stuck terminating"}
	if len(got.Blockers) != 1 || got.Blockers[0] != want {
		t.Fatalf("blockers %+v, want %+v", got.Blockers, want)
	}
	if stuck[1].DeleteNow || len(stuck[1].Blockers) != 0 {
		t.Fatalf("carol owns nothing, so nothing blocks her: %+v", stuck[1])
	}
}

func TestStuckDeletions_AnOrgThatGainedAMemberBlocksAndItsProjectsAreNotListed(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'developer')`, orgSolo, carol)
	w.pendingAt(alice, true, "2 days")
	stuck, err := w.store.StuckDeletions(context.Background(), accountdelete.StuckAfter)
	if err != nil || len(stuck) != 1 {
		t.Fatalf("stuck %+v err %v", stuck, err)
	}
	blockers := stuck[0].Blockers
	if len(blockers) != 1 || blockers[0].Kind != accountdelete.BlockerSharedOrg || blockers[0].OrgID != orgSolo || blockers[0].ProjectID != "" {
		t.Fatalf("blockers %+v, want the shared org alone: the purge refuses on it before it looks at the projects", blockers)
	}
}

func TestStuckDeletions_AContainerWithNoDatabaseBlocks(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	w.exec(`DELETE FROM database_instances WHERE project_id = $1`, projSolo)
	w.exec(`DELETE FROM projects WHERE org_id = $1`, orgSolo)
	w.exec(`INSERT INTO projects (id, org_id, owner_id, name, namespace, status, native) VALUES ('prj-aaaaaaaaaaaa', $1, $2, 'Empty', 'ns', 'DELETED', true)`, orgSolo, alice)
	w.pendingAt(alice, true, "2 days")
	stuck, err := w.store.StuckDeletions(context.Background(), accountdelete.StuckAfter)
	if err != nil || len(stuck) != 1 || len(stuck[0].Blockers) != 1 {
		t.Fatalf("stuck %+v err %v", stuck, err)
	}
	if b := stuck[0].Blockers[0]; b.Kind != accountdelete.BlockerContainer || b.ProjectID != "prj-aaaaaaaaaaaa" || b.ProjectName != "Empty" || b.Status != "DELETED" {
		t.Fatalf("blocker %+v", b)
	}
}

func TestStuckDeletions_OnlyPendingRowsCount(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	w.pendingAt(alice, true, "2 days")
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, due_at) VALUES ($1, 'restoring', 'self', now() - interval '3 days')`, bob)
	w.exec(`INSERT INTO account_deletions (user_id, status, requested_by, due_at, confirm_hash) VALUES ($1, 'confirming', 'self', now() - interval '3 days', 'ch')`, carol)
	if ids := w.stuckIDs(accountdelete.StuckAfter); len(ids) != 1 || ids[0] != alice {
		t.Fatalf("stuck %v, want alice alone: a restoring or unconfirmed row is not a deletion that cannot finish", ids)
	}
}

func TestStuckDeletions_AFinishedDeletionLeavesTheList(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	w.pendingAt(alice, true, "2 days")
	if ids := w.stuckIDs(accountdelete.StuckAfter); len(ids) != 1 {
		t.Fatalf("stuck %v before", ids)
	}
	w.exec(`DELETE FROM database_instances WHERE project_id = $1`, projSolo)
	w.exec(`DELETE FROM projects WHERE org_id = $1`, orgSolo)
	if _, err := w.store.PurgeAccount(context.Background(), alice); err != nil {
		t.Fatal(err)
	}
	if ids := w.stuckIDs(accountdelete.StuckAfter); len(ids) != 0 {
		t.Fatalf("stuck %v after the purge, want none", ids)
	}
}

func TestStuckNotice_IsClaimedOnceAndGivenBack(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	ctx := context.Background()
	w.pendingAt(alice, true, "30 hours")
	address, claimed, err := w.store.ClaimStuckNotice(ctx, alice, accountdelete.StuckAfter)
	if err != nil || !claimed || address != alice+"@example.test" {
		t.Fatalf("first claim: %q %v %v", address, claimed, err)
	}
	if _, again, err := w.store.ClaimStuckNotice(ctx, alice, accountdelete.StuckAfter); err != nil || again {
		t.Fatalf("second claim: %v %v, want it lost", again, err)
	}
	if stuck, _ := w.store.StuckDeletions(ctx, accountdelete.StuckAfter); len(stuck) != 1 || !stuck[0].Notified {
		t.Fatalf("stuck %+v, want the claim shown as notified", stuck)
	}
	if err := w.store.ReleaseStuckNotice(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if _, retry, err := w.store.ClaimStuckNotice(ctx, alice, accountdelete.StuckAfter); err != nil || !retry {
		t.Fatalf("claim after the release: %v %v, want it owed again", retry, err)
	}
}

func TestStuckNotice_OnlyADeleteNowPastTheDayHasOne(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	ctx := context.Background()
	w.pendingAt(alice, true, "20 hours")
	w.pendingAt(bob, false, "40 hours")
	for _, user := range []string{alice, bob, carol} {
		if _, claimed, err := w.store.ClaimStuckNotice(ctx, user, accountdelete.StuckAfter); err != nil || claimed {
			t.Fatalf("%s: claimed %v err %v: a delete-now under a day, a normal deletion and an account with none have no notice", user, claimed, err)
		}
	}
	w.exec(`UPDATE account_deletions SET status = 'restoring' WHERE user_id = $1`, alice)
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '30 hours' WHERE user_id = $1`, alice)
	if _, claimed, err := w.store.ClaimStuckNotice(ctx, alice, accountdelete.StuckAfter); err != nil || claimed {
		t.Fatalf("a cancelled deletion (restoring) was claimed: %v %v", claimed, err)
	}
}

func TestStuckNotice_TwoReplicasClaimItOnce(t *testing.T) {
	w := newWorld(t)
	seedTeam(w)
	w.pendingAt(alice, true, "30 hours")
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, claimed, err := w.store.ClaimStuckNotice(context.Background(), alice, accountdelete.StuckAfter); err == nil && claimed {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d callers claimed the one notice, want exactly 1", wins.Load())
	}
}

// A store whose database is gone answers every read and claim with an error, never with an empty list or a claim:
// "could not read" must never look like "nothing is stuck" or "the mail is settled".
func TestStuck_ADatabaseThatIsGoneIsAnErrorNotAnEmptyAnswer(t *testing.T) {
	w := newWorld(t)
	gone := accountdelete.NewPostgresStore(w.db)
	if err := w.db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if stuck, err := gone.StuckDeletions(ctx, accountdelete.StuckAfter); err == nil || stuck != nil {
		t.Fatalf("list: %v %v", stuck, err)
	}
	if _, claimed, err := gone.ClaimStuckNotice(ctx, alice, accountdelete.StuckAfter); err == nil || claimed {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	if err := gone.ReleaseStuckNotice(ctx, alice); err == nil {
		t.Fatal("release answered success with no database")
	}
}
