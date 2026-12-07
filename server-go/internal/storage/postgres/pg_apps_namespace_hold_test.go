//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-946: the project's own database starts its teardown only once every sibling's teardown has started,
// so no sibling can be cancelled after it; a sibling that holds it is named on the row.

func heldBy(t *testing.T, err error) string {
	t.Helper()
	var held *storage.AppsNamespaceHeldError
	if !errors.As(err, &held) {
		t.Fatalf("got %v, want the refusal to name the sibling that holds the database", err)
	}
	return held.HeldBy
}

func TestTheFirstDatabaseIsNotClaimedWhileARescheduledSiblingCanStillBeCancelled(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	for _, inst := range []*domain.DatabaseInstance{second, first} {
		if err := setStatus(t, store, inst, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("schedule %s: %v", inst.ProjectID, err)
		}
	}
	if err := setStatus(t, store, second, domain.StatusPaused); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("reschedule: %v", err)
	}

	_, err := store.BeginDeletion(first.ProjectID, nil)

	got := heldBy(t, err)
	if got != second.ProjectID {
		t.Fatalf("held by %q, want %q", got, second.ProjectID)
	}
	if err := setStatus(t, store, second, domain.StatusPaused); err != nil {
		t.Fatalf("the sibling can still be cancelled, and is: %v", err)
	}
}

func TestTheFirstDatabaseIsNotDeletedAtOnceWhileASiblingIsOnlyScheduled(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}

	if _, err := store.BeginDeletion(first.ProjectID, nil); heldBy(t, err) != second.ProjectID {
		t.Fatalf("got %v, want the immediate delete held by the scheduled sibling", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.Status != "ACTIVE" {
		t.Fatalf("first row is %s after a refused delete", row.Status)
	}
}

// firstBeingDeleted is the project's own database already DELETING beside a scheduled sibling.
func firstBeingDeleted(t *testing.T) (*Store, *domain.DatabaseInstance) {
	t.Helper()
	store, first, second, _ := legacyWithSibling(t)
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, first.ProjectID); err != nil {
		t.Fatal(err)
	}
	return store, second
}

func TestASiblingIsNotCancelledWhileTheFirstDatabaseIsBeingDeleted(t *testing.T) {
	t.Run("update", func(t *testing.T) {
		store, second := firstBeingDeleted(t)
		if err := setStatus(t, store, second, domain.StatusPaused); !errors.Is(err, storage.ErrProjectDeleting) {
			t.Fatalf("got %v, want the cancel refused", err)
		}
	})
	t.Run("within the org limit", func(t *testing.T) {
		store, second := firstBeingDeleted(t)
		second.Status = string(domain.StatusPaused)
		if err := store.UpdateIfStatusWithinOrgLimit(second, string(domain.StatusPendingDeletion), 5); !errors.Is(err, storage.ErrProjectDeleting) {
			t.Fatalf("got %v, want the cancel refused", err)
		}
	})
}

// Only the project's own database being deleted refuses the cancel, not another sibling's teardown.
func TestASiblingIsCancelledWhileTheFirstDatabaseIsOnlyScheduled(t *testing.T) {
	store, first, second, containerID := legacyWithSibling(t)
	third := inNamespace("proj-third", first.OrgID, first.OrgID+"-proj-third")
	if err := addMore(store, containerID, third); err != nil {
		t.Fatalf("add a third database: %v", err)
	}
	for _, inst := range []*domain.DatabaseInstance{second, third, first} {
		if err := setStatus(t, store, inst, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("schedule %s: %v", inst.ProjectID, err)
		}
	}
	if _, err := store.BeginDeletion(third.ProjectID, nil); err != nil {
		t.Fatalf("start the third's teardown: %v", err)
	}
	second.Status = string(domain.StatusPaused)
	if err := store.UpdateIfStatusWithinOrgLimit(second, string(domain.StatusPendingDeletion), 5); err != nil {
		t.Fatalf("cancel the sibling: %v", err)
	}
}

func TestThePauseThatStartsADeletionIsRefusedBesideALiveSibling(t *testing.T) {
	store, first, _, _ := legacyWithSibling(t)
	first.PauseReason = pauseReasonDeletion

	if err := setStatus(t, store, first, domain.StatusPausing); heldBy(t, err) == "" {
		t.Fatal("the pause for deletion was accepted")
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.Status != "ACTIVE" {
		t.Fatalf("first row is %s after a refused pause", row.Status)
	}
}

// A deletion of a database already paused, or of one whose upgrade is left open, is recorded by its pause
// reason before anything stops; the store refuses that record as it refuses a pause for deletion.
func TestRecordingADeletionOnAPausedOrUpgradingDatabaseIsHeldBySiblings(t *testing.T) {
	for _, status := range []domain.ProvisioningStage{domain.StatusPaused, domain.StatusUpgrading} {
		t.Run(string(status), func(t *testing.T) {
			store, first, _, _ := legacyWithSibling(t)
			if err := setStatus(t, store, first, status); err != nil {
				t.Fatalf("set %s: %v", status, err)
			}
			first.PauseReason = pauseReasonDeletion

			if err := setStatus(t, store, first, status); heldBy(t, err) == "" {
				t.Fatal("the deletion was recorded beside a sibling")
			}
			row, _ := store.FindByProjectID(first.ProjectID)
			if row.Status != string(status) || row.PauseReason != "" {
				t.Fatalf("first row %s (reason %q) after a refused record", row.Status, row.PauseReason)
			}
		})
	}
}

// The cancel's guard is answered before the cancel starts anything again, and the check writes nothing.
func TestTheCancelCheckRefusesWhileTheProjectsOwnDatabaseIsDeleted(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}
	if err := store.CheckDeletionCancel(context.Background(), second.ProjectID); err != nil {
		t.Fatalf("cancel check while the first database stays: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, first.ProjectID); err != nil {
		t.Fatal(err)
	}

	if err := store.CheckDeletionCancel(context.Background(), second.ProjectID); !errors.Is(err, storage.ErrProjectDeleting) {
		t.Fatalf("cancel check: got %v, want ErrProjectDeleting", err)
	}
	row, _ := store.FindByProjectID(second.ProjectID)
	if row.Status != string(domain.StatusPendingDeletion) {
		t.Fatalf("the check left the sibling %s", row.Status)
	}
}

func TestAPauseThatStartsNoDeletionIsNotHeldBySiblings(t *testing.T) {
	store, first, _, _ := legacyWithSibling(t)
	first.PauseReason = "idle"
	if err := setStatus(t, store, first, domain.StatusPausing); err != nil {
		t.Fatalf("idle pause: %v", err)
	}
}

func TestThePauseThatStartsADeletionGoesAheadOnceEverySiblingIsGoing(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}
	first.PauseReason = pauseReasonDeletion
	if err := setStatus(t, store, first, domain.StatusPausing); err != nil {
		t.Fatalf("pause for deletion: %v", err)
	}
	if err := setStatus(t, store, second, domain.StatusPaused); err != nil {
		t.Fatalf("cancel the sibling: %v", err)
	}
	if err := setStatus(t, store, first, domain.StatusPausing); err != nil {
		t.Fatalf("a pause already under way records its progress: %v", err)
	}
}

func TestTheSiblingThatHoldsAScheduledDatabaseIsRecordedUntilItsDeletionStarts(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	if err := store.RecordDeletionHeldBy(first.ProjectID, second.ProjectID); !errors.Is(err, storage.ErrProjectStatusChanged) {
		t.Fatalf("an ACTIVE row: got %v, want ErrProjectStatusChanged", err)
	}
	for _, inst := range []*domain.DatabaseInstance{second, first} {
		if err := setStatus(t, store, inst, domain.StatusPendingDeletion); err != nil {
			t.Fatalf("schedule %s: %v", inst.ProjectID, err)
		}
	}
	if err := store.RecordDeletionHeldBy(first.ProjectID, second.ProjectID); err != nil {
		t.Fatalf("record: %v", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.DeletionHeldBy != second.ProjectID {
		t.Fatalf("deletionHeldBy %q, want %q", row.DeletionHeldBy, second.ProjectID)
	}
	if _, err := store.BeginDeletion(second.ProjectID, nil); err != nil {
		t.Fatalf("start the sibling's teardown: %v", err)
	}
	if _, err := store.BeginDeletion(first.ProjectID, nil); err != nil {
		t.Fatalf("start the first database's teardown: %v", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.DeletionHeldBy != "" {
		t.Fatalf("deletionHeldBy %q survived the start of the teardown", row.DeletionHeldBy)
	}
}

func TestAnUpdateWritesWhatHoldsTheDeletion(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}
	if err := setStatus(t, store, first, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the first: %v", err)
	}
	if err := store.RecordDeletionHeldBy(first.ProjectID, second.ProjectID); err != nil {
		t.Fatal(err)
	}
	first.DeletionHeldBy = ""
	if err := setStatus(t, store, first, domain.StatusPaused); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if row, _ := store.FindByProjectID(first.ProjectID); row.DeletionHeldBy != "" {
		t.Fatalf("deletionHeldBy %q survived the cancel", row.DeletionHeldBy)
	}
}

// whileAnAddIsOpen runs op while an add to the container holds the org lock with its row inserted and not
// committed, lets the add commit once op waits on that lock (or ends), and returns op's result.
func whileAnAddIsOpen(t *testing.T, store *Store, org, containerID string, op func() error) error {
	t.Helper()
	ctx := context.Background()
	inserted, release, added := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		added <- store.WithV2Writer(ctx, func(w storage.ProjectWriter) error {
			_, err := w.InsertContainerDatabase(ctx, inNamespace("proj-late", org, org+"-proj-late"), containerID, true)
			close(inserted)
			if err != nil {
				return err
			}
			<-release
			return nil
		})
	}()
	<-inserted
	result := make(chan error, 1)
	go func() { result <- op() }()
	ended, opErr := waitOnTheOrgLock(t, store, result)
	close(release)
	if err := <-added; err != nil {
		t.Fatalf("add: %v", err)
	}
	if !ended {
		opErr = <-result
	}
	return opErr
}

// waitOnTheOrgLock waits until a session of this database waits on an advisory lock, or until op ends.
func waitOnTheOrgLock(t *testing.T, store *Store, result <-chan error) (bool, error) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-result:
			return true, err
		default:
		}
		var waiting bool
		if err := store.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock' AND wait_event = 'advisory')`).Scan(&waiting); err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		if waiting {
			return false, nil
		}
	}
	return false, nil
}

func TestAScheduleRacingAnAddWaitsForItAndIsRefused(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatal(err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}

	err = whileAnAddIsOpen(t, store, org, container.ID, func() error {
		first.Status = string(domain.StatusPendingDeletion)
		return store.Update(first)
	})

	if heldBy(t, err) != "proj-late" {
		t.Fatalf("got %v, want the schedule held by the database added meanwhile", err)
	}
}

func TestADeletionClaimRacingAnAddWaitsForItAndIsRefused(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatal(err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}

	err = whileAnAddIsOpen(t, store, org, container.ID, func() error {
		_, err := store.BeginDeletion(first.ProjectID, nil)
		return err
	})

	if heldBy(t, err) != "proj-late" {
		t.Fatalf("got %v, want the claim held by the database added meanwhile", err)
	}
}

// The first database's claim holds the org lock and has written DELETING, not committed; a sibling's cancel
// meanwhile must wait for it and then be refused.
func TestASiblingCancelRacingTheFirstDatabasesClaimWaitsForItAndIsRefused(t *testing.T) {
	store, first, second, _ := legacyWithSibling(t)
	if err := setStatus(t, store, second, domain.StatusPendingDeletion); err != nil {
		t.Fatalf("schedule the sibling: %v", err)
	}
	ctx := context.Background()
	claim, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer claim.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if err := lockOrgOfDatabase(ctx, claim, first.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := claim.Exec(`UPDATE database_instances SET status = 'DELETING' WHERE project_id = $1`, first.ProjectID); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- setStatus(t, store, second, domain.StatusPaused) }()

	ended, cancelErr := waitOnTheOrgLock(t, store, result)
	if err := claim.Commit(); err != nil {
		t.Fatal(err)
	}
	if !ended {
		cancelErr = <-result
	}

	if !errors.Is(cancelErr, storage.ErrProjectDeleting) {
		t.Fatalf("got %v, want the cancel refused once the claim committed", cancelErr)
	}
}

func TestAPauseForDeletionRacingAnAddWaitsForItAndIsRefused(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatal(err)
	}
	container, err := store.ProjectForDatabase(context.Background(), first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}

	err = whileAnAddIsOpen(t, store, org, container.ID, func() error {
		first.Status, first.PauseReason = string(domain.StatusPausing), pauseReasonDeletion
		return store.Update(first)
	})

	if heldBy(t, err) != "proj-late" {
		t.Fatalf("got %v, want the pause held by the database added meanwhile", err)
	}
}

// lockWaiters counts the sessions of this database waiting on a lock.
func lockWaiters(t *testing.T, store *Store) int {
	t.Helper()
	var waiting int
	if err := store.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database()
		AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
		t.Fatalf("read the lock waits: %v", err)
	}
	return waiting
}

func waitForLockWaiters(t *testing.T, store *Store, want int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if lockWaiters(t, store) >= want {
			return
		}
	}
	t.Fatalf("fewer than %d sessions waited on a lock", want)
}

// The claim waits on the first database's row with the org lock held; an add arriving meanwhile must wait for
// the claim and then be refused, never pass its check before the claim writes DELETING.
func TestAnAddRacingADeletionClaimWaitsForItAndIsRefused(t *testing.T) {
	store, org := budgetOrg(t, 4000)
	first := instanceRow("proj-first", org)
	if err := store.Create(first); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	container, err := store.ProjectForDatabase(ctx, first.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback() //nolint:errcheck // rollback after a commit is a no-op
	if _, err := holder.Exec(`SELECT 1 FROM database_instances WHERE project_id = $1 FOR UPDATE`, first.ProjectID); err != nil {
		t.Fatal(err)
	}
	claimed, added := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := store.BeginDeletion(first.ProjectID, nil)
		claimed <- err
	}()
	waitForLockWaiters(t, store, 1)
	go func() { added <- addMore(store, container.ID, inNamespace("proj-late", org, org+"-proj-late")) }()
	waitForLockWaiters(t, store, 2)

	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := <-claimed; err != nil {
		t.Fatalf("claim: %v", err)
	}
	addErr := <-added
	refused := errors.Is(addErr, storage.ErrProjectDeleting) || errors.Is(addErr, storage.ErrContainerNotFound)
	if late, _ := store.FindByProjectID("proj-late"); !refused || late != nil {
		t.Fatalf("add: got %v (row %v), want it refused once the claim committed", addErr, late)
	}
}
