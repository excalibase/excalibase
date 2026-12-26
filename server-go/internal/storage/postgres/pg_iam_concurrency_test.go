//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	stressWorkers    = 6
	stressRounds     = 40
	reconcileTimeout = 2 * time.Second
	restoreWindow    = 300 * time.Millisecond
	restorePoll      = 5 * time.Millisecond
)

// A removal that has not committed holds the member row. The reconcile must neither
// wait for it nor write a grant for the member it can still see in its snapshot.
func TestReconcileLeavesNoGrantForAMemberBeingRemoved(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-rev", owner)
	seedDriftedMember(t, store, "org-rev", "u-rev", domain.OrgRoleAdmin)

	removal, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = removal.Rollback() }()
	if _, err := removal.Exec(`DELETE FROM org_members WHERE org_id = 'org-rev' AND user_id = 'u-rev'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(uncheckedCtx(), reconcileTimeout)
	defer cancel()
	if _, err := store.ReconcileIAMMirror(ctx); !errors.Is(err, ErrIAMMirrorIncomplete) {
		t.Fatalf("reconcile beside an uncommitted removal = %v, want it to skip the row and run out the time", err)
	}
	if err := removal.Commit(); err != nil {
		t.Fatal(err)
	}
	wantAttachments(t, store, "org-rev", "u-rev")
}

// A demotion in flight: the reconcile finishes without waiting and the member ends with the new role only.
func TestReconcileLeavesTheNewRoleOfAMemberBeingDemoted(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-dem", owner)
	seedDriftedMember(t, store, "org-dem", "u-dem", domain.OrgRoleAdmin)
	execWithoutTriggers(t, store, insertManagedSQL, "org-dem", "u-dem", ownerPolicy, "*", mirrorSource)

	demotion, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = demotion.Rollback() }()
	if _, err := demotion.Exec(`UPDATE org_members SET role = 'viewer' WHERE org_id = 'org-dem' AND user_id = 'u-dem'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(uncheckedCtx(), reconcileTimeout)
	defer cancel()
	if _, err := store.ReconcileIAMMirror(ctx); !errors.Is(err, ErrIAMMirrorIncomplete) {
		t.Fatalf("reconcile beside an uncommitted demotion = %v, want it to skip the row and run out the time", err)
	}
	if err := demotion.Commit(); err != nil {
		t.Fatal(err)
	}
	wantAttachments(t, store, "org-dem", "u-dem", mirrorOf(viewerPolicy))
}

// Invites, role changes, removals and user deletes run beside repeated reconciles, with the
// owner locks the member changes take. Any error, including a deadlock, fails the test, and
// every membership a worker touched must end with exactly its own mirror row.
func TestReconcileIsSafeBesideMembershipWrites(t *testing.T) {
	fastRetry(t)
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-stress", owner)
	seedOrgWithOwner(t, store, "org-stress-2", owner)
	// The owner keeps their rights: they give the roles below, and nobody gives more than they hold.
	execWithoutTriggers(t, store, `DELETE FROM iam_attachments WHERE user_id <> $1`, owner)
	workers := make([]string, stressWorkers)
	for i := range workers {
		workers[i] = fmt.Sprintf("u-stress-%d", i)
		addInvitee(t, store, workers[i])
	}

	stop := make(chan struct{})
	var restored atomic.Int64
	var reconciles, writers sync.WaitGroup
	reconciles.Add(1)
	go func() {
		defer reconciles.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if _, err := store.ReconcileIAMMirror(uncheckedCtx()); err != nil {
					t.Errorf("reconcile: %v", err)
					return
				}
			}
		}
	}()
	for _, worker := range workers {
		writers.Add(1)
		go func() {
			defer writers.Done()
			churnMembership(t, store, owner, worker)
		}()
	}
	writers.Add(1)
	go func() {
		defer writers.Done()
		churnUsers(t, store, &restored)
	}()
	writers.Wait()
	close(stop)
	reconciles.Wait()

	if restored.Load() == 0 {
		t.Fatal("the reconcile never put a mirror row back for a user about to be deleted, so no insert overlapped a delete")
	}
	if bad := mirrorMismatches(t, store, owner); bad != 0 {
		t.Fatalf("%d memberships touched by a writer disagree with their mirror before the final reconcile", bad)
	}
	reconcile(t, store)
	if bad := mirrorMismatches(t, store, ""); bad != 0 {
		t.Fatalf("%d mirror disagreements after the final reconcile", bad)
	}
}

func churnMembership(t *testing.T, store *Store, owner, user string) {
	ctx := uncheckedCtx()
	roles := []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin}
	change := storage.MemberChange{OrgID: "org-stress", ActorID: owner, UserID: user}
	member := false
	for range stressRounds {
		var err error
		switch {
		case !member:
			err = store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-stress", UserID: user, Role: roles[rand.IntN(len(roles))], AddedBy: user})
			member = err == nil
		case rand.IntN(2) == 0:
			err = store.UpdateOrgMemberRole(ctx, change, roles[rand.IntN(len(roles))])
		default:
			err = store.RemoveOrgMember(ctx, change)
			member = false
		}
		if err != nil {
			t.Errorf("%s: %v", user, err)
			return
		}
	}
}

func churnUsers(t *testing.T, store *Store, restored *atomic.Int64) {
	ctx := uncheckedCtx()
	for round := range stressRounds {
		id := fmt.Sprintf("u-cascade-%d", round)
		addInvitee(t, store, id)
		for _, org := range []string{"org-stress", "org-stress-2"} {
			if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: org, UserID: id, Role: domain.OrgRoleDeveloper, AddedBy: id}); err != nil {
				t.Errorf("add %s: %v", id, err)
				return
			}
		}
		// Drift every round, so the reconcile's insert has something to race the delete for.
		execWithoutTriggers(t, store, `DELETE FROM iam_attachments WHERE user_id = $1`, id)
		restored.Add(int64(waitForMirrorRow(t, store, id)))
		if err := store.DeleteUser(ctx, id); err != nil {
			t.Errorf("delete %s: %v", id, err)
			return
		}
	}
}

// waitForMirrorRow gives the reconcile a moment to put back what the churn deleted untriggered, and
// counts the person's mirror rows then: only a reconcile can have put one back.
func waitForMirrorRow(t *testing.T, store *Store, userID string) int {
	t.Helper()
	deadline := time.Now().Add(restoreWindow)
	for {
		var n int
		if err := store.db.QueryRow(`SELECT count(*) FROM iam_attachments WHERE user_id = $1 AND source = 'mirror'`, userID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 || time.Now().After(deadline) {
			return n
		}
		time.Sleep(restorePoll)
	}
}

// mirrorMismatches counts memberships whose mirror row is missing or wrong and mirror rows no
// membership backs. A non-empty skip leaves that person out: the reconcile may not have reached them yet.
func mirrorMismatches(t *testing.T, store *Store, skip string) int {
	t.Helper()
	var bad int
	err := store.db.QueryRow(`SELECT count(*) FROM (
			SELECT m.org_id, m.user_id FROM org_members m
			LEFT JOIN iam_attachments a ON a.org_id = m.org_id AND a.user_id = m.user_id AND a.source = 'mirror'
			WHERE a.id IS NULL OR a.managed_policy IS DISTINCT FROM iam_managed_policy_for_role(m.role)
			UNION ALL
			SELECT a.org_id, a.user_id FROM iam_attachments a
			WHERE a.source = 'mirror' AND NOT EXISTS (SELECT 1 FROM org_members m WHERE m.org_id = a.org_id AND m.user_id = a.user_id)
		) bad WHERE bad.user_id <> $1`, skip).Scan(&bad)
	if err != nil {
		t.Fatal(err)
	}
	return bad
}
