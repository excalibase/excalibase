//go:build integration

package postgres

import (
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	returnOrg     = "org-return"
	returnProject = "proj-return"
)

// handOver makes the helper accountable for the organization at the given time, as a transfer does.
func (p emailChangeProbe) handOver(orgID, from, to string, at time.Time) {
	p.t.Helper()
	p.file(`UPDATE orgs SET owner_id = $2 WHERE id = $1`, orgID, to)
	p.file(`INSERT INTO org_ownership_transfers (org_id, from_user_id, transferred_at) VALUES ($1, $2, $3)`, orgID, from, at)
}

func (p emailChangeProbe) accountable(orgID string) string {
	p.t.Helper()
	var owner string
	p.must(p.store.db.QueryRow(`SELECT owner_id FROM orgs WHERE id = $1`, orgID).Scan(&owner))
	return owner
}

// The helper demoted the account and asked for a deletion that already scheduled the database. The undo makes the
// account the owner again, moves the database to its restore and gives the kept copy its own last day.
func TestUndo_GivesBackAnOrganizationWithItsDatabase(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("helper")
	seedOrgWithOwner(t, p.store, returnOrg, "mail-a")
	p.addMember(returnOrg, "helper", domain.OrgRoleOwner, "mail-a")
	p.handOver(returnOrg, "mail-a", "helper", p.now)
	p.must(p.store.ChangePrincipalRole(uncheckedCtx(), storage.MemberChange{OrgID: returnOrg, ActorID: "helper", UserID: "mail-a"}, domain.OrgRoleViewer))
	mustExec(t, p.store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at, deletion_due_at)
		VALUES ($1, $2, 'helper', 'PENDING_DELETION', 'team', 'ns-return', '1Gi', false, $3, $4)`, returnProject, returnOrg, p.now, p.now.Add(20*24*time.Hour))
	p.file(`INSERT INTO account_deletions (user_id, status, requested_by, requested_at, due_at, scheduled_projects, queued_projects)
		VALUES ('helper', 'pending', 'self', $1, $2, ARRAY[$3], ARRAY[$3])`, p.now, p.now.Add(20*24*time.Hour), returnProject)
	mustExec(t, p.store, `INSERT INTO retained_backups (project_id, org_id, deployment_mode, deleted_at, purge_after)
		SELECT 'proj-old', $1, 'k8s', $2, requested_at + interval '20 days' FROM account_deletions WHERE user_id = 'helper'`, returnOrg, p.now)

	p.moveAddress("mail-a")
	undone := p.undo("mail-a")

	if owner, role := p.accountable(returnOrg), p.roleIn(returnOrg, "mail-a"); owner != "mail-a" || role != domain.OrgRoleOwner {
		t.Fatalf("accountable is %s and the account is %q", owner, role)
	}
	if role := p.roleIn(returnOrg, "helper"); role != "" {
		t.Fatalf("the helper is still %q", role)
	}
	taken := []domain.TakenOwnership{{OrgName: returnOrg, Email: "helper@example.test"}}
	if !slices.Equal(undone.OwnershipReturned, []string{returnOrg}) || !slices.Equal(undone.OwnershipTaken, taken) || !undone.DatabasesRestoring {
		t.Fatalf("the undo reports returned %v, taken %v, restoring %v", undone.OwnershipReturned, undone.OwnershipTaken, undone.DatabasesRestoring)
	}
	if p.count(`SELECT count(*) FROM account_deletions WHERE user_id = 'helper' AND scheduled_projects = '{}' AND queued_projects = '{}'`) != 1 {
		t.Fatal("the helper's deletion still names the returned database")
	}
	if p.count(`SELECT count(*) FROM account_deletions WHERE user_id = 'mail-a' AND status = 'restoring' AND queued_projects = ARRAY[$1] AND restore_due ? $1`, returnProject) != 1 {
		t.Fatal("the returned database is not in the account's restore")
	}
	if p.count(`SELECT count(*) FROM retained_backups WHERE purge_after = deleted_at + make_interval(secs => $1)`, storage.RetainedServiceBackupPeriod.Seconds()) != 1 {
		t.Fatal("the kept copy still ends on the helper's day")
	}
}

// What the account handed over before the cut-off was its own decision and stays.
func TestUndo_LeavesAnOrganizationHandedOverBeforeTheCutOff(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("helper")
	seedOrgWithOwner(t, p.store, returnOrg, "mail-a")
	p.addMember(returnOrg, "helper", domain.OrgRoleOwner, "mail-a")
	before := p.now.Add(-2 * domain.StudioSessionTTL)
	p.backdate("helper", before)
	p.handOver(returnOrg, "mail-a", "helper", before)

	p.moveAddress("mail-a")
	undone := p.undo("mail-a")

	if owner := p.accountable(returnOrg); owner != "helper" || len(undone.OwnershipReturned) != 0 {
		t.Fatalf("accountable is %s, returned %v", owner, undone.OwnershipReturned)
	}
}

// A helper that attached a deny to the account cannot keep it from its organization that way; what was allowed stays.
func TestUndo_TakesADenyOffTheReturnedOwner(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("helper")
	seedOrgWithOwner(t, p.store, returnOrg, "mail-a")
	p.addMember(returnOrg, "helper", domain.OrgRoleOwner, "mail-a")
	p.handOver(returnOrg, "mail-a", "helper", p.now)
	attach := func(name, document string) string {
		policy, err := p.store.CreatePolicy(uncheckedCtx(), storage.PolicyDraft{OrgID: returnOrg, Name: name, Document: []byte(document), CreatedBy: "helper"})
		p.must(err)
		p.must(p.store.AttachPolicy(uncheckedCtx(), storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: returnOrg, ActorID: "helper", UserID: "mail-a"},
			Policy: customOf(policy.ID), Scope: iam.ScopeAll}))
		return policy.ID
	}
	allows, denies := attach("allows", appGetDocument), attach("denies", denyDocument)
	attached := func(policyID string) int {
		return p.count(`SELECT count(*) FROM iam_attachments WHERE org_id = $1 AND user_id = 'mail-a' AND custom_policy_id = $2`, returnOrg, policyID)
	}
	if attached(allows) != 1 || attached(denies) != 1 {
		t.Fatal("setup: the account should hold both policies")
	}

	p.moveAddress("mail-a")
	p.undo("mail-a")

	if attached(denies) != 0 || attached(allows) != 1 {
		t.Fatalf("the returned owner holds %d denies and %d allows, want 0 and 1", attached(denies), attached(allows))
	}
	if role := p.roleIn(returnOrg, "mail-a"); role != domain.OrgRoleOwner {
		t.Fatalf("the returned owner is %q", role)
	}
}

// The owner who gets an organization back is noted for the pass that opens its ports (EXC-1589).
func TestUndo_NotesThePortsOfAReturnedOrganizationToOpen(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("helper")
	seedOrgWithOwner(t, p.store, returnOrg, "mail-a")
	p.addMember(returnOrg, "helper", domain.OrgRoleOwner, "mail-a")
	p.handOver(returnOrg, "mail-a", "helper", p.now)
	mustExec(t, p.store, `DELETE FROM due_work`)
	p.moveAddress("mail-a")
	p.undo("mail-a")
	if p.count(`SELECT count(*) FROM due_work WHERE kind = $1 AND project_id = $2`, storage.DueAccountOpen, "mail-a") != 1 {
		t.Fatal("nothing noted to open the returned organization's ports")
	}
}
