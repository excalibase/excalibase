//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A pending deletion of an organization somebody else turns out to use: its way back stays, and nothing of it is torn down.

func pendingSolo(t *testing.T) (*world, accountdelete.Request) {
	w := soloWithProject(t)
	req := selfRequest(baseTime)
	if _, err := w.store.RequestDeletion(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	return w, req
}

func (w *world) expediteShared(req accountdelete.Request) {
	w.t.Helper()
	_, err := w.store.ExpediteDeletion(context.Background(), accountdelete.ExpediteKey{CancelHash: req.CancelHash})
	var shared *accountdelete.SharedOrgsError
	if !errors.As(err, &shared) || len(shared.Orgs) != 1 || !shared.DuringGrace {
		w.t.Errorf("delete now: %v", err)
	}
}

func TestSharedOrg_DeleteNowIsRefusedAndTheCancelLinkStillWorks(t *testing.T) {
	w, req := pendingSolo(t)
	w.holder(orgSolo, bob)
	w.expediteShared(req)
	if _, err := w.store.CancelDeletion(context.Background(), req.CancelHash, time.Now()); err != nil {
		t.Fatalf("cancel: %v", err)
	}
}

// Access written while delete now is being decided: it waits for the write and then sees it.
func TestSharedOrg_DeleteNowSeesAGrantStillBeingMade(t *testing.T) {
	w, req := pendingSolo(t)
	grant, err := w.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = grant.Rollback() }()
	if _, err := grant.Exec(`INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope) VALUES ($1, $2, 'DeveloperAccess', '*')`, orgSolo, bob); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.expediteShared(req)
	}()
	w.waitForALockWait()
	if err := grant.Commit(); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestSharedOrg_TheDeadlineOfAHeldDeletionEndsNoWayBack(t *testing.T) {
	w, _ := pendingSolo(t)
	w.exec(`UPDATE account_deletions SET link_owed = true, requested_at = now() - interval '30 days' WHERE user_id = $1`, alice)
	w.holder(orgSolo, bob)
	expired, err := w.store.ExpireHolds(context.Background(), 20*24*time.Hour)
	if err != nil || len(expired) != 0 || w.count(`SELECT count(*) FROM account_deletions WHERE NOT delete_now AND cancel_hash IS NOT NULL`) != 1 {
		t.Fatalf("expired %v, %v", expired, err)
	}
	w.exec(`DELETE FROM iam_attachments WHERE user_id = $1`, bob)
	if expired, err := w.store.ExpireHolds(context.Background(), 20*24*time.Hour); err != nil || len(expired) != 1 {
		t.Fatalf("control, an organization of one: %v %v", expired, err)
	}
}

// The teardown of a project the deletion moved toward deletion is held, and staff see the deletion as stuck.
func TestSharedOrg_AScheduledProjectIsNotTornDown(t *testing.T) {
	for name, mark := range map[string]string{
		"queued":     `UPDATE account_deletions SET queued_projects = ARRAY[$1] WHERE $1 <> ''`,
		"delete now": `UPDATE account_deletions SET delete_now = true, scheduled_projects = ARRAY[$1] WHERE $1 <> ''`,
	} {
		t.Run(name, func(t *testing.T) {
			w, _ := pendingSolo(t)
			w.exec(mark, projSolo)
			w.exec(`UPDATE account_deletions SET due_at = now() - interval '2 days' WHERE user_id = $1`, alice)
			w.holder(orgSolo, bob)
			if _, err := w.pg.BeginDeletion(projSolo, nil); !errors.Is(err, storage.ErrProjectHeldByAccountDeletion) {
				t.Fatalf("got %v", err)
			}
			if got := w.blockerKinds(); len(got) != 1 || got[0] != accountdelete.BlockerSharedOrg {
				t.Fatalf("blockers %v", got)
			}
			w.exec(`DELETE FROM iam_attachments WHERE user_id = $1`, bob)
			if _, err := w.pg.BeginDeletion(projSolo, nil); err != nil {
				t.Fatalf("control, an organization of one: %v", err)
			}
		})
	}
}

// The way on the page names for someone a deny keeps from owning: the deny goes, a role for the organization stays.
func TestSharedOrg_APersonWithADenyCanTakeTheOrgOnceTheDenyIsGone(t *testing.T) {
	w := soloWithProject(t)
	ctx := credgen.Unchecked(context.Background())
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'admin')`, orgSolo, bob)
	deny, err := w.pg.CreatePolicy(ctx, storage.PolicyDraft{OrgID: orgSolo, Name: "denier", CreatedBy: alice,
		Document: []byte(`{"version":1,"statements":[{"effect":"deny","actions":["database:Delete"],"resources":["*"]}]}`)})
	if err != nil {
		t.Fatal(err)
	}
	change := storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: orgSolo, ActorID: alice, UserID: bob},
		Policy: storage.PolicyRef{CustomID: deny.ID}, Scope: "*"}
	if err := w.pg.AttachPolicy(ctx, change); err != nil {
		t.Fatal(err)
	}
	role := change
	role.Policy = storage.PolicyRef{Managed: "DeveloperAccess"}
	if err := w.pg.AttachPolicy(ctx, role); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.TransferOwnership(ctx, orgSolo, alice, bob); !errors.Is(err, accountdelete.ErrTargetNotEligible) {
		t.Fatalf("with the deny, a role does not help: %v", err)
	}
	if err := w.pg.DetachPolicy(ctx, change); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.TransferOwnership(ctx, orgSolo, alice, bob); err != nil {
		t.Fatalf("after the deny is gone: %v", err)
	}
}
