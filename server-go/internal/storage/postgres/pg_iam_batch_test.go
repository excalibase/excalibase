//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A backfill larger than one batch finishes, counts every row once, and a member whose row is
// held by an open write is left for a later run once the time is up instead of looping.
func TestBackfillRunsInBatchesAndEndsBesideALockedRow(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-batch", owner)
	defer func(old int) { iamMirrorBatchSize = old }(iamMirrorBatchSize)
	iamMirrorBatchSize = 3
	const members = 8
	for i := range members {
		seedDriftedMember(t, store, "org-batch", fmt.Sprintf("u-batch-%d", i), domain.OrgRoleDeveloper)
	}
	holder, err := store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.Exec(`SELECT 1 FROM org_members WHERE org_id = 'org-batch' AND user_id = 'u-batch-4' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	drift, err := store.ReconcileIAMMirror(ctx)
	if !errors.Is(err, ErrIAMMirrorIncomplete) || drift != (IAMDrift{Missing: members - 1}) {
		t.Fatalf("drift beside a locked row = %+v, %v, want %d missing and an incomplete run", drift, err, members-1)
	}
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 1}) {
		t.Fatalf("next drift = %+v, want the skipped row only", drift)
	}
	if bad := mirrorMismatches(t, store, ""); bad != 0 {
		t.Fatalf("%d mirror disagreements after the backfill", bad)
	}
}

func TestStaleRowsAreRemovedInBatches(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-stale-batch", owner)
	defer func(old int) { iamMirrorBatchSize = old }(iamMirrorBatchSize)
	iamMirrorBatchSize = 2
	for i := range 5 {
		id := fmt.Sprintf("u-sb-%d", i)
		addInvitee(t, store, id)
		execWithoutTriggers(t, store, insertManagedSQL, "org-stale-batch", id, viewerPolicy, "*", mirrorSource)
	}
	if drift := reconcile(t, store); drift != (IAMDrift{Stale: 5}) {
		t.Fatalf("drift = %+v, want 5 stale", drift)
	}
	wantAttachments(t, store, "org-stale-batch", owner, mirrorOf(ownerPolicy))
}

// An iam attachment of the same managed policy at the same scope no longer swallows the mirror row.
func TestMirrorRowSitsBesideAnIamRowOfTheSamePolicy(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := context.Background()
	seedOrgWithOwner(t, store, "org-same", owner)
	addInvitee(t, store, "u-same")
	mustExec(t, store, insertMemberSQL, "org-same", "u-same", domain.OrgRoleViewer)
	mustExec(t, store, insertManagedSQL, "org-same", "u-same", adminPolicy, "*", iamSource)
	mustExec(t, store, `UPDATE org_members SET role = 'admin' WHERE org_id = 'org-same' AND user_id = 'u-same'`)
	both := []string{iamSource + ":" + adminPolicy + ":*", mirrorOf(adminPolicy)}
	wantAttachments(t, store, "org-same", "u-same", both...)

	mustExec(t, store, `DELETE FROM iam_attachments WHERE org_id = 'org-same' AND user_id = 'u-same' AND source = 'iam'`)
	wantAttachments(t, store, "org-same", "u-same", mirrorOf(adminPolicy))
	if drift, err := store.ReconcileIAMMirror(ctx); err != nil || drift.Total() != 0 {
		t.Fatalf("reconcile of a settled person = %+v, %v", drift, err)
	}
}

func TestReconcileAddsAMirrorRowBesideAnIamRowOfTheSamePolicy(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-same-2", owner)
	seedDriftedMember(t, store, "org-same-2", "u-same-2", domain.OrgRoleAdmin)
	execWithoutTriggers(t, store, insertManagedSQL, "org-same-2", "u-same-2", adminPolicy, "*", iamSource)
	if drift := reconcile(t, store); drift != (IAMDrift{Missing: 1}) {
		t.Fatalf("drift = %+v, want 1 missing", drift)
	}
	wantAttachments(t, store, "org-same-2", "u-same-2", iamSource+":"+adminPolicy+":*", mirrorOf(adminPolicy))
}
