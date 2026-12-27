//go:build integration

package accountdelete_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Who counts as "someone else uses this organization": a member, or a person who holds a policy in it.

// holder gives the user a policy on one project of the org and no member row.
func (w *world) holder(org, user string) {
	w.t.Helper()
	w.exec(`INSERT INTO iam_attachments (org_id, user_id, managed_policy, scope) VALUES ($1, $2, 'ProjectDeveloper', $3)`, org, user, "project/"+projSolo)
}

// leftover is the project list row a removed person leaves behind; it gives no access.
func (w *world) leftover(org, project, user string) {
	w.t.Helper()
	w.exec(`INSERT INTO project_members (project_id, org_id, user_id, role, container_id)
		SELECT d.project_id, $1, $3, 'developer', d.container_id FROM database_instances d WHERE d.project_id = $2`, org, project, user)
}

func soloWithProject(t *testing.T) *world {
	w := newWorld(t)
	w.user(alice, "user")
	w.user(bob, "user")
	w.org(orgSolo, alice, nil)
	w.project(projSolo, orgSolo)
	return w
}

func (w *world) deadline(org string) sql.NullTime {
	w.t.Helper()
	var at sql.NullTime
	if err := w.db.QueryRow(`SELECT account_deletion_deadline($1)`, org).Scan(&at); err != nil {
		w.t.Fatal(err)
	}
	return at
}

func (w *world) owns(user, project string) bool {
	w.t.Helper()
	owns, err := w.store.OwnsProject(context.Background(), user, project)
	if err != nil {
		w.t.Fatal(err)
	}
	return owns
}

func (w *world) blockerKinds() []string {
	w.t.Helper()
	stuck, err := w.store.StuckDeletions(context.Background(), accountdelete.StuckAfter)
	if err != nil || len(stuck) != 1 {
		w.t.Fatalf("stuck %+v err %v", stuck, err)
	}
	kinds := []string{}
	for _, blocker := range stuck[0].Blockers {
		kinds = append(kinds, blocker.Kind)
	}
	return kinds
}

func TestSharedOrg_APersonWithOnlyAPolicyBlocksUntilRemoved(t *testing.T) {
	w := soloWithProject(t)
	w.holder(orgSolo, bob)
	ctx := context.Background()

	_, err := w.store.RequestDeletion(ctx, selfRequest(baseTime))
	var shared *accountdelete.SharedOrgsError
	if !errors.As(err, &shared) || len(shared.Orgs) != 1 || shared.Orgs[0].OtherMembers != 1 {
		t.Fatalf("got %v", err)
	}
	if w.count(`SELECT count(*) FROM account_deletions`) != 0 || w.count(`SELECT count(*) FROM users WHERE id = $1 AND active`, alice) != 1 {
		t.Fatal("a refused request changed the account")
	}

	if err := w.pg.RemovePrincipal(credgen.Unchecked(ctx), storage.MemberChange{OrgID: orgSolo, ActorID: alice, UserID: bob}); err != nil {
		t.Fatalf("remove: %v", err)
	}
	revoked, err := w.store.RequestDeletion(ctx, selfRequest(baseTime))
	if err != nil || len(revoked.Scheduled) != 1 {
		t.Fatalf("after the removal: %+v %v", revoked, err)
	}
}

func TestSharedOrg_APersonWithARowAndAPolicyCountsOnce(t *testing.T) {
	w := soloWithProject(t)
	w.exec(`INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'developer')`, orgSolo, bob)
	holdings, err := w.store.DeletionHoldings(context.Background(), alice)
	if err != nil || len(holdings.Orgs) != 1 || holdings.Orgs[0].OtherMembers != 1 {
		t.Fatalf("holdings %+v %v", holdings, err)
	}
}

func TestSharedOrg_ALeftoverProjectListRowDoesNotShareTheOrg(t *testing.T) {
	w := soloWithProject(t)
	w.leftover(orgSolo, projSolo, bob)
	ctx := context.Background()
	revoked, err := w.store.RequestDeletion(ctx, selfRequest(baseTime))
	if err != nil || len(revoked.Scheduled) != 1 {
		t.Fatalf("request: %+v %v", revoked, err)
	}
	if !w.owns(alice, projSolo) || !w.deadline(orgSolo).Valid {
		t.Fatal("the leftover row made the organization look shared")
	}
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '2 days' WHERE user_id = $1`, alice)
	if got := w.blockerKinds(); len(got) != 1 || got[0] != accountdelete.BlockerProject {
		t.Fatalf("blockers %v", got)
	}
	if err := w.pg.Delete(projSolo); err != nil {
		t.Fatal(err)
	}
	w.exec(`DELETE FROM projects WHERE org_id = $1`, orgSolo)
	if _, err := w.store.PurgeAccount(ctx, alice); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if w.count(`SELECT count(*) FROM orgs WHERE id = $1`, orgSolo) != 0 {
		t.Fatal("the organization stayed")
	}
}

// A deletion already pending when somebody else turns out to hold access: nothing more of the org is deleted.
func TestSharedOrg_APendingDeletionLeavesAnOrgSomeoneElseHoldsAccessIn(t *testing.T) {
	w := soloWithProject(t)
	ctx := context.Background()
	if _, err := w.store.RequestDeletion(ctx, selfRequest(baseTime)); err != nil {
		t.Fatal(err)
	}
	if !w.owns(alice, projSolo) || !w.deadline(orgSolo).Valid {
		t.Fatal("control: an organization of one is the account's to delete")
	}
	w.holder(orgSolo, bob)
	if w.owns(alice, projSolo) {
		t.Fatal("the project is still this deletion's to delete")
	}
	if at := w.deadline(orgSolo); at.Valid {
		t.Fatalf("kept copies are cut short at %v", at.Time)
	}
	w.exec(`UPDATE account_deletions SET due_at = now() - interval '2 days' WHERE user_id = $1`, alice)
	if got := w.blockerKinds(); len(got) != 1 || got[0] != accountdelete.BlockerSharedOrg {
		t.Fatalf("blockers %v", got)
	}
	if _, err := w.store.PurgeAccount(ctx, alice); !errors.Is(err, accountdelete.ErrOrgShared) {
		t.Fatalf("purge: %v", err)
	}
}

// The way on the page names for someone with custom access only: a role for the whole organization, then the handover.
func TestSharedOrg_APersonGivenAnOrgRoleCanTakeTheOrg(t *testing.T) {
	w := soloWithProject(t)
	w.holder(orgSolo, bob)
	ctx := credgen.Unchecked(context.Background())
	if _, err := w.store.TransferOwnership(ctx, orgSolo, alice, bob); !errors.Is(err, accountdelete.ErrTargetNotEligible) {
		t.Fatalf("before the role: %v", err)
	}
	if err := w.pg.AttachPolicy(ctx, storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: orgSolo, ActorID: alice, UserID: bob},
		Policy: storage.PolicyRef{Managed: "DeveloperAccess"}, Scope: "*"}); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if _, err := w.store.TransferOwnership(ctx, orgSolo, alice, bob); err != nil {
		t.Fatalf("after the role: %v", err)
	}
	if _, err := w.store.RequestDeletion(context.Background(), selfRequest(baseTime)); err != nil {
		t.Fatalf("delete the old owner: %v", err)
	}
}
