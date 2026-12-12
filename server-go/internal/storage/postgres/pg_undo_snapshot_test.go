//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	snapshotOrg  = "org-snap"
	lockOrderKey = "EXSKLOCK01"
)

// undoErr runs the undo of userID's change and returns its error, for a test that runs it beside another transaction.
func (p emailChangeProbe) undoErr(userID string) error {
	_, err := p.store.RevertStudioEmailChange(uncheckedCtx(), "revert-"+userID, "unusable", p.now.Add(time.Hour))
	return err
}

// A member the mover added and then moved to attachments only, by attaching a deny, has no member row left.
// The undo still removes them: their attachments go, and they count as removed.
func TestUndo_RemovesAMemberTheMoverMovedToAttachmentsOnly(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("hidden")
	seedOrgWithOwner(t, p.store, snapshotOrg, "mail-a")
	denier, err := p.store.CreatePolicy(uncheckedCtx(), storage.PolicyDraft{OrgID: snapshotOrg, Name: "denier", Document: []byte(denyDocument), CreatedBy: "mail-a"})
	p.must(err)

	p.moveAddress("mail-a")
	p.addMember(snapshotOrg, "hidden", domain.OrgRoleViewer, "mail-a")
	p.must(p.store.AttachPolicy(uncheckedCtx(), storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: snapshotOrg, ActorID: "mail-a", UserID: "hidden"},
		Policy: customOf(denier.ID), Scope: iam.ScopeAll}))
	if p.member(snapshotOrg, "hidden") || p.count(`SELECT count(*) FROM iam_attachments WHERE org_id = $1 AND user_id = 'hidden'`, snapshotOrg) == 0 {
		t.Fatal("setup: the member should hold attachments only")
	}

	undone := p.undo("mail-a")
	if left := p.count(`SELECT count(*) FROM iam_attachments WHERE org_id = $1 AND user_id = 'hidden'`, snapshotOrg); left != 0 {
		t.Fatalf("a member the mover added kept %d attachments after the undo", left)
	}
	if undone.MembersRemoved != 1 {
		t.Fatalf("the member held by attachments only was not counted as removed: %d", undone.MembersRemoved)
	}
}

// lockOrderCase is a membership write from another owner that holds a lock the undo needs, then asks for one
// the undo would take next if it took them in another order than the write paths.
type lockOrderCase struct {
	name string
	// first is what the other write holds before the undo starts; then is what it asks for while the undo waits.
	// accountID is the service account in the org the account keyed.
	first, then func(tx *sql.Tx, accountID string) error
}

func lockOrderCases() []lockOrderCase {
	ctx := context.Background()
	return []lockOrderCase{
		{"a role change on one added member while the undo removes two",
			func(tx *sql.Tx, accountID string) error {
				_, err := tx.Exec(`SELECT 1 FROM org_members WHERE org_id = $1 AND user_id = 'ab-second' FOR UPDATE`, snapshotOrg)
				return err
			},
			func(tx *sql.Tx, accountID string) error {
				_, err := lockOwnersAndMember(ctx, tx, storage.MemberChange{OrgID: snapshotOrg, ActorID: "mail-b", UserID: "ab-second"})
				return err
			}},
		{"a demotion of the account that revokes its keys",
			func(tx *sql.Tx, accountID string) error {
				_, err := lockOwnersAndMember(ctx, tx, storage.MemberChange{OrgID: snapshotOrg, ActorID: "mail-b", UserID: "mail-a"})
				return err
			},
			func(tx *sql.Tx, accountID string) error {
				_, err := tx.Exec(revokeMakerKeysSQL, accountID, "mail-a")
				return err
			}},
		// Keys after owners in the undo, owners after the key here: Postgres aborts the undo, which then runs again.
		{"a write by a service account the mover keyed",
			func(tx *sql.Tx, accountID string) error {
				actor := domain.ServiceAccountActor(accountID)
				return credgen.Hold(credgen.WithServiceKey(ctx, actor, lockOrderKey), tx, actor)
			},
			func(tx *sql.Tx, accountID string) error {
				_, err := lockOwnersAndMember(ctx, tx, storage.MemberChange{OrgID: snapshotOrg, ActorID: domain.ServiceAccountActor(accountID), UserID: "mail-b"})
				return err
			}},
	}
}

// The undo takes its locks in the write paths' order: the account first, then the owners' and the added
// members' rows of an org in one go, and the account's keys after them. A membership write in flight then
// only waits for the undo, or the undo for it; the other write is never aborted, and an undo aborted as a
// deadlock runs again.
func TestUndo_TakesLocksInTheWritePathsOrder(t *testing.T) {
	for _, write := range lockOrderCases() {
		t.Run(write.name, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.people("aa-first", "ab-second")
			seedOrgWithOwner(t, p.store, snapshotOrg, "mail-a")
			p.addMember(snapshotOrg, "mail-b", domain.OrgRoleOwner, "mail-a")
			p.backdate("mail-b", p.now.Add(-2*domain.StudioSessionTTL))
			accountID := seedServiceAccount(t, p.store, snapshotOrg, "ci")
			p.keyServiceAccount(lockOrderKey, accountID, "mail-a")
			p.moveAddress("mail-a")
			p.addMember(snapshotOrg, "aa-first", domain.OrgRoleViewer, "mail-a")
			p.addMember(snapshotOrg, "ab-second", domain.OrgRoleViewer, "mail-a")

			other, err := p.store.db.BeginTx(context.Background(), nil)
			p.must(err)
			defer func() { _ = other.Rollback() }()
			p.must(write.first(other, accountID))
			undone := make(chan error, 1)
			go func() { undone <- p.undoErr("mail-a") }()
			p.waitForLockWait()
			if err := write.then(other, accountID); err != nil {
				t.Fatalf("the other write was aborted beside the undo: %v", err)
			}
			p.must(other.Commit())
			if err := <-undone; err != nil {
				t.Fatalf("the undo was aborted beside another write: %v", err)
			}
			if p.member(snapshotOrg, "aa-first") || p.member(snapshotOrg, "ab-second") {
				t.Fatal("the undo left a member the mover added")
			}
		})
	}
}

// A mover cannot bury a change under noise: the review holds every change, newest first, with exact counts by
// kind, and the undo's counts for the mail are exact too.
func TestUndoReview_HoldsEveryChangeNewestFirstWithExactCounts(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("promoted")
	seedOrgWithOwner(t, p.store, snapshotOrg, "mail-a")
	p.addMember(snapshotOrg, "promoted", domain.OrgRoleViewer, "mail-a")
	p.backdate("promoted", p.now.Add(-2*domain.StudioSessionTTL))
	p.moveAddress("mail-a")
	const noise = 600
	p.file(`INSERT INTO access_changes_made (org_id, kind, subject_id, changed_by, changed_at)
		SELECT $1, 'policy_edit', 'noise', 'mail-a', $2::timestamptz + n * interval '1 second' FROM generate_series(1, $3::int) AS n`, snapshotOrg, p.now.Add(-time.Hour), noise)
	p.must(p.store.ChangePrincipalRole(uncheckedCtx(), storage.MemberChange{OrgID: snapshotOrg, ActorID: "mail-a", UserID: "promoted"}, domain.OrgRoleAdmin))

	undone := p.undo("mail-a")
	if undone.Listed[domain.AccessChangePolicyEdit] != noise || undone.Listed[domain.AccessChangeOrgAccess] != 1 {
		t.Fatalf("the undo's counts are not exact: %v", undone.Listed)
	}
	review, err := p.store.UndoneStudioEmailChange(uncheckedCtx(), "mail-a", p.now.Add(2*time.Hour), firstPage)
	p.must(err)
	if review.Total != noise+1 || review.Counts[domain.AccessChangePolicyEdit] != noise || review.Counts[domain.AccessChangeOrgAccess] != 1 {
		t.Fatalf("the review's total or counts are not exact: %d %v", review.Total, review.Counts)
	}
	if len(review.Changes) != domain.UndoReviewPageSize || review.Changes[0].Kind != domain.AccessChangeOrgAccess || review.Changes[0].Subject != "promoted@example.test" {
		t.Fatalf("the newest change is not first: %+v", review.Changes[:min(1, len(review.Changes))])
	}
	last, err := p.store.UndoneStudioEmailChange(uncheckedCtx(), "mail-a", p.now.Add(2*time.Hour), domain.UndoReviewPage{Offset: noise, Limit: domain.UndoReviewPageSize})
	p.must(err)
	if len(last.Changes) != 1 || last.Offset != noise || last.Total != noise+1 {
		t.Fatalf("the last page: offset %d total %d, %d changes", last.Offset, last.Total, len(last.Changes))
	}
}

// The review is what the undo recorded: deleting the service account the mover keyed, keying a colleague's
// account from the owner's, re-adding a removed member or renaming the org afterwards changes nothing in it.
func TestUndoReview_StaysAsTheUndoRecordedIt(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("removed")
	seedOrgWithOwner(t, p.store, snapshotOrg, "mail-a")
	p.addMember(snapshotOrg, "mail-b", domain.OrgRoleOwner, "mail-a")
	p.backdate("mail-b", p.now.Add(-2*domain.StudioSessionTTL))
	keyed := seedServiceAccount(t, p.store, snapshotOrg, "keyed")
	colleagues := seedServiceAccount(t, p.store, snapshotOrg, "colleagues")
	target := seedServiceAccount(t, p.store, snapshotOrg, "target")
	p.keyServiceAccount("EXSKKEYED1", keyed, "mail-a")
	p.moveAddress("mail-a")
	p.addMember(snapshotOrg, "removed", domain.OrgRoleViewer, "mail-a")
	for _, actor := range []string{keyed, colleagues} {
		p.file(`INSERT INTO access_changes_made (org_id, kind, subject_id, changed_by, changed_at) VALUES ($1, 'service_account_enabled', $2, $3, $4)`,
			snapshotOrg, target, domain.ServiceAccountActor(actor), p.now.Add(-time.Minute))
	}

	p.undo("mail-a")
	before := p.reviewed("mail-a")
	if len(before) != 1 || before[0].Kind != domain.AccessChangeServiceAccountEnabled || before[0].Subject != "target" || before[0].OrgName != snapshotOrg {
		t.Fatalf("the review does not hold what the keyed account changed: %+v", before)
	}
	p.must(p.store.DeleteServiceAccount(uncheckedCtx(), snapshotOrg, keyed))
	p.keyServiceAccount("EXSKCOLL01", colleagues, "mail-a")
	p.addMember(snapshotOrg, "removed", domain.OrgRoleViewer, "mail-b")
	p.file(`UPDATE orgs SET name = 'renamed' WHERE id = $1`, snapshotOrg)
	after := p.reviewed("mail-a")
	if len(after) != len(before) || after[0] != before[0] {
		t.Fatalf("the review changed after the undo:\nbefore %+v\nafter  %+v", before, after)
	}
}

// Only a member the undo kept because they were the org's last owner is listed as kept. A member someone else
// added again after the mover is neither removed nor listed as kept.
func TestUndoReview_ListsAsKeptOnlyTheLastOwner(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("readded")
	seedOrgWithOwner(t, p.store, snapshotOrg, "mail-a")
	p.addMember(snapshotOrg, "mail-b", domain.OrgRoleOwner, "mail-a")
	p.backdate("mail-b", p.now.Add(-2*domain.StudioSessionTTL))
	p.moveAddress("mail-a")
	p.addMember(snapshotOrg, "readded", domain.OrgRoleViewer, "mail-a")
	p.must(p.store.RemoveOrgMember(uncheckedCtx(), storage.MemberChange{OrgID: snapshotOrg, ActorID: "mail-b", UserID: "readded"}))
	p.addMember(snapshotOrg, "readded", domain.OrgRoleViewer, "mail-b")

	undone := p.undo("mail-a")
	if !p.member(snapshotOrg, "readded") || undone.MembersRemoved != 0 {
		t.Fatal("the undo removed a member someone else added again")
	}
	if kept := listed(p.reviewed("mail-a"), domain.AccessChangeMemberKept, "readded@example.test"); kept != 0 || undone.Listed[domain.AccessChangeMemberKept] != 0 {
		t.Fatalf("a member someone else added again is listed as kept as the last owner: %d", kept)
	}
}

// Two owners the mover added, then left as the only owners: the undo removes one and keeps the other, so the
// org is never left without an owner however many it removes.
func TestUndo_KeepsOneOfTwoAddedOwnersWhenTheyAreTheOnlyOwners(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("aa-owner", "ab-owner")
	seedOrgWithOwner(t, p.store, snapshotOrg, "mail-a")
	p.moveAddress("mail-a")
	p.addMember(snapshotOrg, "aa-owner", domain.OrgRoleOwner, "mail-a")
	p.addMember(snapshotOrg, "ab-owner", domain.OrgRoleOwner, "mail-a")
	p.must(p.store.RemoveOrgMember(uncheckedCtx(), storage.MemberChange{OrgID: snapshotOrg, ActorID: "mail-a", UserID: "mail-a"}))

	undone := p.undo("mail-a")
	owners := p.count(`SELECT count(*) FROM org_members WHERE org_id = $1 AND role = $2`, snapshotOrg, domain.OrgRoleOwner)
	if owners != 1 || undone.MembersRemoved != 1 || undone.Listed[domain.AccessChangeMemberKept] != 1 {
		t.Fatalf("owners left %d, removed %d, kept %v; want one of each", owners, undone.MembersRemoved, undone.Listed)
	}
}
