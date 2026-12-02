//go:build integration

package postgres

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	dueLease = time.Minute
	dueKind  = storage.DueFunctionTasks
)

func dueStore(t *testing.T) *Store { return testStore(t) }

func claimOne(t *testing.T, s *Store, owner string, now time.Time) []storage.DueWork {
	t.Helper()
	got, err := s.ClaimDueWork(context.Background(), owner, now, dueLease, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestClaimReturnsOnlyRowsThatAreDue(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	if err := s.SeedDueWork(ctx, dueKind, "p-due", now.Add(-time.Second), now); err != nil {
		t.Fatal(err)
	}
	if err := s.SeedDueWork(ctx, dueKind, "p-later", now.Add(time.Hour), now); err != nil {
		t.Fatal(err)
	}
	got := claimOne(t, s, "a", now)
	if len(got) != 1 || got[0].ProjectID != "p-due" || got[0].Attempts != 1 {
		t.Fatalf("claimed %+v, want only p-due on its first attempt", got)
	}
}

func TestSeedLeavesAnExistingRowAlone(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	later := now.Add(time.Hour)
	_ = s.SeedDueWork(ctx, dueKind, "p", later, now)
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	if got := claimOne(t, s, "a", now); len(got) != 0 {
		t.Fatalf("a second seed pulled the row forward: %+v", got)
	}
}

func TestAHeldRowIsNotClaimedAgainUntilItsLeaseExpires(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	if len(claimOne(t, s, "a", now)) != 1 {
		t.Fatal("first claim should win")
	}
	if got := claimOne(t, s, "b", now.Add(dueLease/2)); len(got) != 0 {
		t.Fatalf("a row under a live lease was claimed by another replica: %+v", got)
	}
	got := claimOne(t, s, "b", now.Add(dueLease+time.Second))
	if len(got) != 1 || got[0].Attempts != 2 {
		t.Fatalf("expired lease not taken over with a counted attempt: %+v", got)
	}
}

func TestManyClaimersNeverShareARow(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	for i := range 40 {
		_ = s.SeedDueWork(ctx, dueKind, "p"+string(rune('a'+i%26))+string(rune('a'+i/26)), now.Add(-time.Second), now)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for r := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := s.ClaimDueWork(ctx, "replica-"+string(rune('0'+r)), now, dueLease, 7, nil)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, row := range rows {
				seen[row.ProjectID]++
			}
		}()
	}
	wg.Wait()
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("%s claimed %d times in one window", id, n)
		}
	}
	if len(seen) != 40 {
		t.Fatalf("claimed %d distinct rows, want 40", len(seen))
	}
}

func TestACompletionFromAStaleOwnerChangesNothing(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	later := now.Add(dueLease + time.Second)
	claimOne(t, s, "b", later) // a's lease expired; b took over
	if ok, err := s.CompleteDueWork(ctx, dueKind, "p", "a", later.Add(time.Hour), later); err != nil || ok {
		t.Fatalf("stale owner completed the row: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.ExtendDueWork(ctx, dueKind, "p", "a", later, dueLease); ok {
		t.Fatal("stale owner extended a lease it lost")
	}
	if ok, err := s.CompleteDueWork(ctx, dueKind, "p", "b", later.Add(time.Hour), later); err != nil || !ok {
		t.Fatalf("current owner could not complete: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "c", later.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("completed row is due again: %+v", got)
	}
}

func TestExtendKeepsTheRowFromAnotherReplica(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	mid := now.Add(dueLease - time.Second)
	if ok, err := s.ExtendDueWork(ctx, dueKind, "p", "a", mid, dueLease); err != nil || !ok {
		t.Fatalf("extend: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", now.Add(dueLease+time.Second)); len(got) != 0 {
		t.Fatalf("extended lease was taken over: %+v", got)
	}
}

func TestNotifyOnlyMovesARowSoonerAndNeverIntoThePast(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(time.Hour), now)
	_ = s.NotifyDueWork(ctx, dueKind, "p", now.Add(2*time.Hour), now)
	if got := claimOne(t, s, "a", now.Add(30*time.Minute)); len(got) != 0 {
		t.Fatalf("a later notify moved the row: %+v", got)
	}
	_ = s.NotifyDueWork(ctx, dueKind, "p", now.Add(time.Minute), now)
	if got := claimOne(t, s, "a", now.Add(2*time.Minute)); len(got) != 1 {
		t.Fatal("an earlier notify did not move the row sooner")
	}
	_ = s.NotifyDueWork(ctx, dueKind, "q", time.Unix(0, 0), now)
	if got := claimOne(t, s, "a", now.Add(-time.Hour)); len(got) != 0 {
		t.Fatalf("a due time in the past was stored as is: %+v", got)
	}
}

func TestANotifyDuringARunKeepsTheRowDueAtThatTimeWhenItCompletes(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	mid := now.Add(time.Second)
	_ = s.NotifyDueWork(ctx, dueKind, "p", now.Add(30*time.Minute), mid)
	_ = s.NotifyDueWork(ctx, dueKind, "p", now.Add(50*time.Minute), mid) // later: must not move it
	end := now.Add(2 * time.Second)
	if ok, err := s.CompleteDueWork(ctx, dueKind, "p", "a", end.Add(time.Hour), end); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", now.Add(20*time.Minute)); len(got) != 0 {
		t.Fatalf("row due before the announced time: %+v", got)
	}
	if got := claimOne(t, s, "b", now.Add(31*time.Minute)); len(got) != 1 {
		t.Fatal("work announced during the run waited for the run's far due time")
	}
}

func TestFailRearmsWithTheErrorAndReleaseDoesNotCountAnAttempt(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	retry := now.Add(10 * time.Second)
	if ok, err := s.FailDueWork(ctx, dueKind, "p", "a", retry, now, "boom"); err != nil || !ok {
		t.Fatalf("fail: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", now.Add(5*time.Second)); len(got) != 0 {
		t.Fatal("failed row came back before its retry time")
	}
	got := claimOne(t, s, "b", retry)
	if len(got) != 1 || got[0].Attempts != 2 {
		t.Fatalf("retry claim %+v, want attempts 2", got)
	}
	if ok, _ := s.ReleaseDueWork(ctx, dueKind, "p", "b"); !ok {
		t.Fatal("release refused")
	}
	again := claimOne(t, s, "c", retry)
	if len(again) != 1 || again[0].Attempts != 2 {
		t.Fatalf("a released claim was counted as an attempt: %+v", again)
	}
}

func TestDeletingAProjectRemovesItsDueWork(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	if err := s.DeleteDueWork(ctx, dueKind, "p"); err != nil {
		t.Fatal(err)
	}
	if got := claimOne(t, s, "a", now); len(got) != 0 {
		t.Fatalf("deleted row claimed: %+v", got)
	}
}

func TestProjectsWithFunctionsListsEachDeployedProjectOnce(t *testing.T) {
	s, ctx := dueStore(t), context.Background()
	for _, row := range [][2]string{{"p1", "a"}, {"p1", "b"}, {"p2", "a"}} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO edge_functions (project_id, id, doc) VALUES ($1, $2, '{}'::jsonb)`, row[0], row[1]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ProjectsWithFunctions(ctx)
	if err != nil || len(got) != 2 || got[0] != "p1" || got[1] != "p2" {
		t.Fatalf("got %v err %v, want [p1 p2]", got, err)
	}
}

// A row another transaction is working on is passed over, not waited for: the
// claim returns the rest at once.
func TestAClaimDoesNotWaitForARowAnotherTransactionHolds(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "held", now.Add(-2*time.Second), now)
	_ = s.SeedDueWork(ctx, dueKind, "free", now.Add(-time.Second), now)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM due_work WHERE project_id = 'held' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	claimCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	got, err := s.ClaimDueWork(claimCtx, "a", now, dueLease, 10, nil)
	if err != nil || len(got) != 1 || got[0].ProjectID != "free" {
		t.Fatalf("claimed %+v err %v, want only the free row without waiting", got, err)
	}
}

func TestAClaimTakesOnlyTheKindsAskedFor(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, storage.DueFunctionTasks, "p", now.Add(-time.Second), now)
	_ = s.SeedDueWork(ctx, storage.DueBackup, "p", now.Add(-time.Second), now)
	got, err := s.ClaimDueWork(ctx, "a", now, dueLease, 10, []string{storage.DueBackup})
	if err != nil || len(got) != 1 || got[0].Kind != storage.DueBackup {
		t.Fatalf("claimed %+v err %v, want only the backup row", got, err)
	}
	if none, _ := s.ClaimDueWork(ctx, "a", now, dueLease, 10, []string{}); len(none) != 0 {
		t.Fatalf("an empty kind list claimed %+v", none)
	}
}

// The holder's lease can run out without anyone taking the row over; an
// announcement then must still survive the holder's late completion.
func TestAnAnnouncementOnARowWhoseLeaseRanOutIsNotLostWhenTheHolderCompletes(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	late := now.Add(dueLease + time.Minute)
	_ = s.NotifyDueWork(ctx, dueKind, "p", late.Add(time.Minute), late)
	if ok, err := s.CompleteDueWork(ctx, dueKind, "p", "a", late.Add(time.Hour), late); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", late.Add(2*time.Minute)); len(got) != 1 {
		t.Fatal("the announcement was lost: the row waited for the holder's far due time")
	}
}

func TestRemoveDeletesTheOwnersRowUnlessWorkWasAnnouncedDuringTheRun(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "idle", now.Add(-time.Second), now)
	_ = s.SeedDueWork(ctx, dueKind, "woken", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	_ = s.NotifyDueWork(ctx, dueKind, "woken", now.Add(time.Minute), now)
	if ok, err := s.RemoveDueWork(ctx, dueKind, "idle", "a"); err != nil || !ok {
		t.Fatalf("idle row not removed: ok=%v err=%v", ok, err)
	}
	if ok, _ := s.RemoveDueWork(ctx, dueKind, "woken", "a"); ok {
		t.Fatal("a row with an announcement was deleted")
	}
	if ok, _ := s.RemoveDueWork(ctx, dueKind, "woken", "someone-else"); ok {
		t.Fatal("a non-owner deleted the row")
	}
}

func TestArmReplacesWhateverTheRowHeldIncludingALaterTime(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(time.Hour), now)
	if err := s.ArmDueWork(ctx, dueKind, "p", now.Add(3*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if got := claimOne(t, s, "a", now.Add(2*time.Hour)); len(got) != 0 {
		t.Fatalf("re-timed to a later hour but claimed an hour early: %+v", got)
	}
	if got := claimOne(t, s, "a", now.Add(3*time.Hour+time.Second)); len(got) != 1 {
		t.Fatal("not due at the new time")
	}
}

// Re-timing a schedule while a replica holds its due row must neither take the
// row from that replica (its follow-up, the backup, would be skipped) nor be
// overwritten by the time the holder worked out before the change.
func TestArmOnARowAReplicaIsRunningTakesEffectWhenItCompletes(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	if err := s.ArmDueWork(ctx, dueKind, "p", now.Add(3*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.CompleteDueWork(ctx, dueKind, "p", "a", now.Add(time.Hour), now); err != nil || !ok {
		t.Fatalf("the holder lost its row to a re-arm: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", now.Add(2*time.Hour)); len(got) != 0 {
		t.Fatalf("the holder's older time won over the re-timed schedule: %+v", got)
	}
	if got := claimOne(t, s, "b", now.Add(3*time.Hour+time.Second)); len(got) != 1 {
		t.Fatal("not due at the re-timed schedule")
	}
}

// Turning a schedule back on while a replica is deleting its row must keep the row.
func TestRemoveKeepsARowThatWasReTimedDuringTheRun(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	if err := s.ArmDueWork(ctx, dueKind, "p", now.Add(2*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.RemoveDueWork(ctx, dueKind, "p", "a"); err != nil || ok {
		t.Fatalf("the re-timed row was deleted: ok=%v err=%v", ok, err)
	}
	if ok, err := s.CompleteDueWork(ctx, dueKind, "p", "a", now, now); err != nil || !ok {
		t.Fatalf("complete: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", now.Add(2*time.Hour+time.Second)); len(got) != 1 {
		t.Fatal("the re-armed schedule was lost")
	}
}

// A failed run of a re-timed row follows the new schedule, not the retry backoff.
func TestFailOnAReTimedRowFollowsTheNewSchedule(t *testing.T) {
	s, ctx, now := dueStore(t), context.Background(), time.Now()
	_ = s.SeedDueWork(ctx, dueKind, "p", now.Add(-time.Second), now)
	claimOne(t, s, "a", now)
	_ = s.ArmDueWork(ctx, dueKind, "p", now.Add(2*time.Hour), now)
	if ok, err := s.FailDueWork(ctx, dueKind, "p", "a", now.Add(10*time.Second), now, "boom"); err != nil || !ok {
		t.Fatalf("fail: ok=%v err=%v", ok, err)
	}
	if got := claimOne(t, s, "b", now.Add(time.Minute)); len(got) != 0 {
		t.Fatalf("a failed re-timed row retried on the old backoff: %+v", got)
	}
}
