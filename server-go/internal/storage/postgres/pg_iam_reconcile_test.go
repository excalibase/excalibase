//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func reconcile(t *testing.T, store *Store) IAMDrift {
	t.Helper()
	drift, err := store.ReconcileIAMMirror(context.Background())
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	return drift
}

// seedDriftedMember adds a member without its mirror row, as a restore would.
func seedDriftedMember(t *testing.T, store *Store, orgID, userID, role string) {
	t.Helper()
	addInvitee(t, store, userID)
	execWithoutTriggers(t, store, insertMemberSQL, orgID, userID, role)
}

func TestBackfillByReconcile(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-fill", owner)
	seedDriftedMember(t, store, "org-fill", "u-fill-1", domain.OrgRoleViewer)
	seedDriftedMember(t, store, "org-fill", "u-fill-2", domain.OrgRoleAdmin)
	seedDriftedMember(t, store, "org-fill", "u-fill-odd", "Superuser")

	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 2}) {
		t.Fatalf("first drift = %+v, want 2 missing", drift)
	}
	wantAttachments(t, store, "org-fill", "u-fill-1", mirrorOf(viewerPolicy))
	wantAttachments(t, store, "org-fill", "u-fill-2", mirrorOf(adminPolicy))
	wantAttachments(t, store, "org-fill", "u-fill-odd")
	if drift := reconcile(t, store); drift.Total() != 0 {
		t.Fatalf("a second run found drift %+v", drift)
	}
}

// A member removed where the trigger did not run (an older binary after a restore, a replica
// apply) keeps no grant after the reconcile, and one demoted there keeps the new role only.
func TestMemberRemovedByOldBinaryHasNoAttachmentAfterReconcile(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-old", owner)
	addInvitee(t, store, "u-old")
	addInvitee(t, store, "u-demoted")
	mustExec(t, store, insertMemberSQL, "org-old", "u-old", domain.OrgRoleAdmin)
	mustExec(t, store, insertMemberSQL, "org-old", "u-demoted", domain.OrgRoleOwner)
	execWithoutTriggers(t, store, `DELETE FROM org_members WHERE org_id = 'org-old' AND user_id = 'u-old'`)
	execWithoutTriggers(t, store, `UPDATE org_members SET role = 'viewer' WHERE org_id = 'org-old' AND user_id = 'u-demoted'`)

	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 1, Stale: 2}) {
		t.Fatalf("drift = %+v, want 1 missing and 2 stale", drift)
	}
	wantAttachments(t, store, "org-old", "u-old")
	wantAttachments(t, store, "org-old", "u-demoted", mirrorOf(viewerPolicy))
}

func TestReconcileTouchesMirrorRowsOnly(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-only", owner)
	addInvitee(t, store, "u-only")
	mustExec(t, store, insertMemberSQL, "org-only", "u-only", domain.OrgRoleViewer)
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-only', 'org-only', 'p', '{"version":1,"statements":[]}', true)`)
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id, source) VALUES ('org-only', 'u-only', 'pol-only', 'iam')`)
	mustExec(t, store, insertManagedSQL, "org-only", "u-only", adminPolicy, "project/prj-a", iamSource)
	// an iam row for a person with no membership at all is not the mirror's business
	addInvitee(t, store, "u-outsider")
	mustExec(t, store, insertManagedSQL, "org-only", "u-outsider", ownerPolicy, "*", iamSource)
	execWithoutTriggers(t, store, `DELETE FROM iam_attachments WHERE org_id = 'org-only' AND source = 'mirror' AND user_id = $1`, owner)

	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 1}) {
		t.Fatalf("drift = %+v, want 1 missing", drift)
	}
	wantAttachments(t, store, "org-only", "u-only", mirrorOf(viewerPolicy), "iam:pol-only:*", "iam:AdminAccess:project/prj-a")
	wantAttachments(t, store, "org-only", "u-outsider", "iam:OwnerAccess:*")
}

func TestReconcileRepairsAWrongMirrorRole(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-wrong", owner)
	execWithoutTriggers(t, store, `UPDATE iam_attachments SET managed_policy = 'ViewerAccess' WHERE org_id = 'org-wrong'`)
	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 1, Stale: 1}) {
		t.Fatalf("drift = %+v", drift)
	}
	wantAttachments(t, store, "org-wrong", owner, mirrorOf(ownerPolicy))
}

// The reconcile waits for another replica's run instead of overlapping it.
func TestReconcileWaitsForTheLock(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-lock", owner)
	execWithoutTriggers(t, store, `DELETE FROM iam_attachments`)
	lease, got, err := store.LeaderLock(iamMirrorLockKey).Acquire(context.Background())
	if err != nil || !got {
		t.Fatalf("hold the lock: %v %v", got, err)
	}
	done := make(chan IAMDrift, 1)
	go func() {
		drift, _ := newReplica(t, store).ReconcileIAMMirror(context.Background())
		done <- drift
	}()
	select {
	case drift := <-done:
		t.Fatalf("reconcile ran while another replica held the lock: %+v", drift)
	case <-time.After(700 * time.Millisecond):
	}
	if err := lease.Release(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case drift := <-done:
		if drift.Missing != 1 {
			t.Fatalf("drift after the wait = %+v", drift)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reconcile never ran after the lock was released")
	}
}

func TestTwoReplicasReconcilingAtOnceRepairEachRowOnce(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-two", owner)
	const drifted = 40
	for i := range drifted {
		seedDriftedMember(t, store, "org-two", "u-two-"+string(rune('a'+i/26))+string(rune('a'+i%26)), domain.OrgRoleDeveloper)
	}
	replicas := []*Store{store, newReplica(t, store)}
	results := make(chan IAMDrift, len(replicas))
	for _, replica := range replicas {
		go func() {
			drift, err := replica.ReconcileIAMMirror(context.Background())
			if err != nil {
				t.Errorf("reconcile: %v", err)
			}
			results <- drift
		}()
	}
	total := IAMDrift{}
	for range replicas {
		drift := <-results
		total.Missing += drift.Missing
		total.Stale += drift.Stale
	}
	if total != (IAMDrift{Missing: drifted}) {
		t.Fatalf("combined drift = %+v, want %d missing", total, drifted)
	}
	if got := countRows(t, store, "iam_attachments"); got != drifted+1 {
		t.Fatalf("attachments = %d, want %d", got, drifted+1)
	}
}

// newReplica is a second control-plane process: its own pool and its own lock session.
func newReplica(t *testing.T, store *Store) *Store {
	t.Helper()
	replica, err := New(store.databaseURL)
	if err != nil {
		t.Fatalf("second replica: %v", err)
	}
	t.Cleanup(func() { replica.Close() })
	return replica
}
