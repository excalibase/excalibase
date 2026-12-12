//go:build integration

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const grantsOrg = "org-a"

func (p emailChangeProbe) people(ids ...string) {
	p.t.Helper()
	for _, id := range ids {
		p.must(p.store.CreateUser(credgen.Unchecked(uncheckedCtx()), &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	}
}

func (p emailChangeProbe) addMember(orgID, userID, role, by string) {
	p.t.Helper()
	p.must(p.store.AddOrgMember(credgen.Unchecked(uncheckedCtx()), &domain.OrgMember{OrgID: orgID, UserID: userID, Role: role, AddedBy: by}))
}

func (p emailChangeProbe) roleIn(orgID, userID string) string {
	p.t.Helper()
	var role string
	_ = p.store.db.QueryRow(`SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`, orgID, userID).Scan(&role)
	return role
}

func (p emailChangeProbe) attachments(orgID, userID string) int {
	return p.count(`SELECT count(*) FROM iam_attachments WHERE org_id = $1 AND user_id = $2 AND source = 'iam'`, orgID, userID)
}

func (p emailChangeProbe) projectRole(projectID, userID string) string {
	p.t.Helper()
	var role string
	_ = p.store.db.QueryRow(`SELECT role FROM project_members m WHERE `+memberOfProject+` AND m.user_id = $2`, projectID, userID).Scan(&role)
	return role
}

// backdate moves every grant made to userID back to at, as if it had been made then.
func (p emailChangeProbe) backdate(userID string, at time.Time) {
	p.file(`UPDATE member_grants SET granted_at = $2 WHERE user_id = $1`, userID, at)
}

func (p emailChangeProbe) moveAddress(userID string) {
	p.t.Helper()
	p.ask(userID, userID+"-moved@example.test", "hash-"+userID)
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(uncheckedCtx()), userID, "hash-"+userID, "revert-"+userID, p.now)
	p.must(err)
}

func (p emailChangeProbe) undo(userID string) *domain.StudioEmailRevert {
	p.t.Helper()
	undone, err := p.store.RevertStudioEmailChange(credgen.Unchecked(uncheckedCtx()), "revert-"+userID, "unusable", p.now.Add(time.Hour))
	p.must(err)
	return undone
}

// reviewed reads, page by page, every change the last undo of userID recorded for review.
func (p emailChangeProbe) reviewed(userID string) []domain.AccessChangeListed {
	p.t.Helper()
	var changes []domain.AccessChangeListed
	for offset := 0; ; offset += domain.UndoReviewMaxPageSize {
		review, err := p.store.UndoneStudioEmailChange(uncheckedCtx(), userID, p.now.Add(2*time.Hour), domain.UndoReviewPage{Offset: offset, Limit: domain.UndoReviewMaxPageSize})
		p.must(err)
		if review == nil {
			p.t.Fatal("no undo review")
		}
		changes = append(changes, review.Changes...)
		if len(review.Changes) < domain.UndoReviewMaxPageSize {
			return changes
		}
	}
}

// listed counts the undo's listed changes of kind whose subject is subject.
func listed(undone []domain.AccessChangeListed, kind, subject string) int {
	found := 0
	for _, change := range undone {
		if change.Kind == kind && change.Subject == subject {
			found++
		}
	}
	return found
}

// The undo removes the members the mover added directly; every other access change the
// mover made stays as it is and is listed for the owner. What others granted, and what
// the account granted before the cut-off, is neither touched nor listed.
func TestUndo_RemovesMembersTheMoverAddedAndListsTheRest(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(uncheckedCtx())
	p.people("partner", "added", "promoted", "attached", "earlier", "by-other")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	p.addMember(grantsOrg, "mail-b", domain.OrgRoleAdmin, "mail-a")
	p.addMember(grantsOrg, "partner", domain.OrgRoleViewer, "mail-a")
	p.addMember(grantsOrg, "promoted", domain.OrgRoleViewer, "mail-a")
	p.addMember(grantsOrg, "attached", domain.OrgRoleViewer, "mail-a")
	p.addMember(grantsOrg, "earlier", domain.OrgRoleViewer, "mail-a")
	for _, id := range []string{"mail-b", "partner", "promoted", "attached", "earlier"} {
		p.backdate(id, p.now.Add(-time.Hour-domain.StudioSessionTTL))
	}

	p.moveAddress("mail-a")
	p.addMember(grantsOrg, "added", domain.OrgRoleAdmin, "mail-a")
	p.addMember(grantsOrg, "by-other", domain.OrgRoleDeveloper, "mail-b")
	p.must(p.store.ChangePrincipalRole(ctx, storage.MemberChange{OrgID: grantsOrg, ActorID: "mail-a", UserID: "promoted"}, domain.OrgRoleAdmin))
	p.must(p.store.AttachPolicy(ctx, storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: grantsOrg, ActorID: "mail-a", UserID: "attached"},
		Policy: storage.PolicyRef{Managed: managedIDOf(domain.OrgRoleAdmin)}, Scope: "project/prj-a"}))
	p.must(p.store.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: grantsOrg, ActorID: "mail-a", UserID: "partner"}, domain.OrgRoleAdmin))
	p.must(p.store.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: grantsOrg, ActorID: "mail-b", UserID: "earlier"}, domain.OrgRoleDeveloper))

	undone := p.undo("mail-a")
	review := p.reviewed("mail-a")
	if p.member(grantsOrg, "added") || undone.MembersRemoved != 1 {
		t.Fatalf("a member the mover added directly stayed in after the undo: removed %d", undone.MembersRemoved)
	}
	if p.roleIn(grantsOrg, "promoted") != domain.OrgRoleAdmin || p.roleIn(grantsOrg, "partner") != domain.OrgRoleAdmin || p.attachments(grantsOrg, "attached") != 1 {
		t.Fatal("the undo rolled back a role or attachment change; those are listed, not rolled back")
	}
	for _, person := range []string{"promoted", "partner", "attached"} {
		if listed(review, domain.AccessChangeOrgAccess, person+"@example.test") != 1 {
			t.Fatalf("the mover's change to %s is not listed once: %+v", person, review)
		}
	}
	if len(review) != 3 || undone.Listed[domain.AccessChangeOrgAccess] != 3 || len(undone.Listed) != 1 {
		t.Fatalf("the undo listed what others did or what was done before the cut-off: %+v %v", review, undone.Listed)
	}
	if review[0].OrgName != grantsOrg || review[0].OrgID != grantsOrg {
		t.Fatalf("a listed change does not name its org: %+v", review[0])
	}
	if !p.member(grantsOrg, "by-other") || p.roleIn(grantsOrg, "earlier") != domain.OrgRoleDeveloper || p.roleIn(grantsOrg, "mail-a") != domain.OrgRoleOwner {
		t.Fatal("the undo took what another member granted, or the account's own membership")
	}
}

// Project members the mover added and project roles it raised stay, and are listed.
func TestUndo_ListsProjectMembersAndRolesTheMoverGave(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(uncheckedCtx())
	first, _, added := twoDatabases(t, p.store, "org-p")
	p.people("raised")
	for _, id := range []string{added, "raised"} {
		p.addMember("org-p", id, domain.OrgRoleViewer, "owner-org-p")
	}
	p.must(p.store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-p", UserID: "raised", Role: domain.ProjectRoleViewer, AddedBy: "owner-org-p"}))

	p.moveAddress("mail-a")
	p.must(p.store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-p", UserID: added, Role: domain.ProjectRoleAdmin, AddedBy: "mail-a"}))
	p.must(p.store.UpdateProjectMemberRole(ctx, first, "raised", domain.ProjectRoleAdmin, "mail-a"))

	p.undo("mail-a")
	review := p.reviewed("mail-a")
	if p.projectRole(first, added) != domain.ProjectRoleAdmin || p.projectRole(first, "raised") != domain.ProjectRoleAdmin {
		t.Fatal("the undo rolled back a project membership or role; those are listed, not rolled back")
	}
	if listed(review, domain.AccessChangeProjectMember, p.email(added)) != 1 || listed(review, domain.AccessChangeProjectRole, "raised@example.test") != 1 {
		t.Fatalf("the project changes are not listed: %+v", review)
	}
}

// The cut-off is the request less the longest a session lives, never the oldest access key:
// what the owner set up before that, a second step above all, survives an undo even when the
// account holds a key older than all of it.
func TestUndo_CutOffIsTheRequestLessASessionLifetime(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("old-friend", "thief")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	beforeCutOff := p.now.Add(-domain.StudioSessionTTL - time.Hour)
	withinSession := p.now.Add(-domain.StudioSessionTTL + time.Hour)
	p.file(`INSERT INTO access_tokens (token_hash, token_prefix, user_id, name, scopes, created_at) VALUES ('ci-key', 'x', 'mail-a', 'ci', 'api', $1)`, p.now.Add(-400*24*time.Hour))
	p.enrol("mail-a", beforeCutOff)
	p.addMember(grantsOrg, "old-friend", domain.OrgRoleDeveloper, "mail-a")
	p.backdate("old-friend", beforeCutOff)
	p.addMember(grantsOrg, "thief", domain.OrgRoleAdmin, "mail-a")
	p.backdate("thief", withinSession)
	p.invite("mail-a", "early@example.test", beforeCutOff)
	p.invite("mail-a", "late@example.test", withinSession)
	p.drain("drain-early", "mail-a", beforeCutOff)
	p.drain("drain-late", "mail-a", withinSession)

	p.moveAddress("mail-a")
	undone := p.undo("mail-a")
	if undone.SecondStepRemoved || p.secondStepRows("mail-a") != 2 {
		t.Fatalf("an owner's second step from before the cut-off was removed: %+v", undone)
	}
	if !p.member(grantsOrg, "old-friend") || p.openInvites("early@example.test") != 2 || p.drains("drain-early") != 1 {
		t.Fatalf("the undo reached back past the cut-off to the oldest access key: friend=%v invites=%d drains=%d",
			p.member(grantsOrg, "old-friend"), p.openInvites("early@example.test"), p.drains("drain-early"))
	}
	if p.member(grantsOrg, "thief") || p.openInvites("late@example.test") != 0 || p.drains("drain-late") != 0 {
		t.Fatal("what a session stolen before the request did survived the undo")
	}
}

// Removing a member the mover added never leaves an org without an owner: the mover makes
// an accomplice owner, then leaves, and the undo keeps the accomplice and lists them.
func TestUndo_NeverRemovesAnOrgsLastOwner(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(uncheckedCtx())
	p.people("accomplice", "second")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	seedOrgWithOwner(t, p.store, "org-two-owners", "mail-a")
	p.addMember("org-two-owners", "mail-b", domain.OrgRoleOwner, "mail-a")
	p.backdate("mail-b", p.now.Add(-2*domain.StudioSessionTTL))

	p.moveAddress("mail-a")
	p.addMember(grantsOrg, "accomplice", domain.OrgRoleOwner, "mail-a")
	p.addMember("org-two-owners", "second", domain.OrgRoleOwner, "mail-a")
	p.must(p.store.RemoveOrgMember(ctx, storage.MemberChange{OrgID: grantsOrg, ActorID: "mail-a", UserID: "mail-a"}))

	undone := p.undo("mail-a")
	if p.roleIn(grantsOrg, "accomplice") != domain.OrgRoleOwner {
		t.Fatal("the undo removed the last owner of an org")
	}
	if review := p.reviewed("mail-a"); listed(review, domain.AccessChangeMemberKept, "accomplice@example.test") != 1 || undone.Listed[domain.AccessChangeMemberKept] != 1 {
		t.Fatalf("the kept owner is not listed: %+v", review)
	}
	if p.member("org-two-owners", "second") || undone.MembersRemoved != 1 {
		t.Fatalf("an added owner was kept in an org that has another owner: removed %d", undone.MembersRemoved)
	}
}

// A member the undo removes loses the SDK keys they made in that org, through the
// same pending revoke as the account's own; their keys elsewhere stay.
func TestUndo_RevokesTheSDKKeysOfMembersItRemoves(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("accomplice")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	p.moveAddress("mail-a")
	p.addMember(grantsOrg, "accomplice", domain.OrgRoleAdmin, "mail-a")
	for keyID, org := range map[int64]string{11: grantsOrg, 12: "org-elsewhere"} {
		p.must(p.store.RecordSDKKeyMade(credgen.Unchecked(uncheckedCtx()), domain.SDKKeyMade{ProjectID: "proj-" + org, OrgSlug: org, KeyID: keyID, CreatedBy: "accomplice"}))
	}

	undone := p.undo("mail-a")
	if len(undone.SDKKeys) != 1 || undone.SDKKeys[0].KeyID != 11 {
		t.Fatalf("the undo handed back %+v", undone.SDKKeys)
	}
	if p.count(`SELECT count(*) FROM sdk_keys_made WHERE key_id = 11 AND revoke_pending_at IS NOT NULL`) != 1 ||
		p.count(`SELECT count(*) FROM sdk_keys_made WHERE key_id = 12 AND revoke_pending_at IS NULL`) != 1 {
		t.Fatal("the removed member's key in the org is not pending revoke, or their key elsewhere is")
	}
}

// A revoke the auth service did not take is not lost: the row stays, pending,
// until a revoke succeeds, and retries back off up to a bound.
func TestUndo_KeepsSDKKeysPendingUntilTheyAreRevoked(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(uncheckedCtx())
	made := domain.SDKKeyMade{ProjectID: "proj-1", OrgSlug: "acme", KeyID: 7, CreatedBy: "mail-a"}
	p.must(p.store.RecordSDKKeyMade(ctx, made))
	p.moveAddress("mail-a")
	undone := p.undo("mail-a")
	if len(undone.SDKKeys) != 1 || p.count(`SELECT count(*) FROM sdk_keys_made WHERE key_id = 7 AND revoke_pending_at IS NOT NULL`) != 1 {
		t.Fatalf("the undo forgot the key before it was revoked: %+v", undone.SDKKeys)
	}
	undoneAt := p.now.Add(time.Hour)
	if due, err := p.store.ClaimSDKKeyRevokes(ctx, undoneAt, 10); err != nil || len(due) != 0 {
		t.Fatalf("a key the undo is revoking right now was claimed by the sweep: %v %v", due, err)
	}
	later := undoneAt.Add(domain.SDKKeyRevokeLease)
	due, err := p.store.ClaimSDKKeyRevokes(ctx, later, 10)
	p.must(err)
	if len(due) != 1 || due[0].KeyID != 7 {
		t.Fatalf("the sweep claimed %+v", due)
	}
	if again, _ := p.store.ClaimSDKKeyRevokes(ctx, later, 10); len(again) != 0 {
		t.Fatal("a claimed key was claimed twice")
	}
	for range 20 {
		p.must(p.store.DelaySDKKeyRevoke(ctx, made, later))
	}
	var seconds float64
	p.must(p.store.db.QueryRow(`SELECT EXTRACT(EPOCH FROM revoke_next_at - $1) FROM sdk_keys_made WHERE key_id = 7`, later).Scan(&seconds))
	wait := time.Duration(seconds) * time.Second
	if wait != domain.SDKKeyRevokeMaxBackoff {
		t.Fatalf("after 20 failures the next try waits %s, not the bound %s", wait, domain.SDKKeyRevokeMaxBackoff)
	}
	p.must(p.store.ForgetRevokedSDKKey(ctx, made))
	if p.count(`SELECT count(*) FROM sdk_keys_made WHERE key_id = 7`) != 0 {
		t.Fatal("a revoked key's row stayed")
	}
}

func (p emailChangeProbe) drain(id, maker string, at time.Time) {
	p.file(`INSERT INTO log_drains (id, project_id, name, kind, url, cursor_ns, next_attempt_at, created_by, created_at, updated_at, container_id)
		VALUES ($1, 'proj-x', $1, 'https', 'https://collector.example.test', 0, $3, $2, $3, $3, 'proj-x')`, id, maker, at)
}

func (p emailChangeProbe) drains(id string) int {
	return p.count(`SELECT count(*) FROM log_drains WHERE id = $1`, id)
}

// A drain set up since the cut-off ships project logs to an address the mover
// chose; the undo removes it. Older drains, and other people's, stay.
func TestUndo_RemovesLogDrainsMadeSinceTheCutOff(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.drain("drain-before", "mail-a", p.now.Add(-domain.StudioSessionTTL-time.Hour))
	p.moveAddress("mail-a")
	p.drain("drain-movers", "mail-a", p.now.Add(time.Minute))
	p.drain("drain-other", "mail-b", p.now.Add(time.Minute))
	undone := p.undo("mail-a")
	if p.drains("drain-movers") != 0 || undone.LogDrainsRemoved != 1 {
		t.Fatalf("the mover's drain survived the undo: %+v", undone)
	}
	if p.drains("drain-before") != 1 || p.drains("drain-other") != 1 {
		t.Fatal("the undo removed a drain from before the cut-off or another account's")
	}
}

// An accept waits on the inviter's row before it spends the invite, so an undo
// that holds that row and drops the invite never waits on the accept in turn.
func TestAcceptWaitsForAnUndoOfTheInvitersChange(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("joiner")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	p.file(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at, created_at) VALUES ($1, 'joiner@example.test', 'admin', 'mail-a', 'inv-race', $2, $3)`,
		grantsOrg, p.now.Add(time.Hour), p.now)

	undo, err := p.store.db.BeginTx(uncheckedCtx(), nil)
	p.must(err)
	defer func() { _ = undo.Rollback() }()
	_, err = undo.Exec(`UPDATE users SET credential_generation = credential_generation + 1, email = 'undo-' || email WHERE id = 'mail-a'`)
	p.must(err)

	accepted := make(chan error, 1)
	go func() {
		_, err := p.store.AcceptPendingInvite(credgen.Unchecked(uncheckedCtx()), "inv-race", "joiner", p.now)
		accepted <- err
	}()
	p.waitForLockWait()
	_, err = undo.Exec(`SET LOCAL lock_timeout = '5s'`)
	p.must(err)
	if _, err := undo.Exec(`DELETE FROM pending_invites WHERE token_hash = 'inv-race'`); err != nil {
		t.Fatalf("the undo waited on the accept: %v", err)
	}
	p.must(undo.Commit())
	if err := <-accepted; !errors.Is(err, storage.ErrInviteInvalid) {
		t.Fatalf("the accept went through an invite the undo dropped: %v", err)
	}
	if p.member(grantsOrg, "joiner") {
		t.Fatal("the invitee joined through an invite the undo dropped")
	}
}

// waitForLockWait returns once another backend waits on a lock.
func (p emailChangeProbe) waitForLockWait() {
	p.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if p.count(`SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()`) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	p.t.Fatal("nothing waited on the undo's lock")
}

// A membership with no one named as giving it is refused, and nothing is added:
// an unrecorded grant would survive the giver's undo.
func TestAGrantWithNoGiverIsRefused(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(uncheckedCtx())
	p.people("nobodys")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	if err := p.store.AddOrgMember(ctx, &domain.OrgMember{OrgID: grantsOrg, UserID: "nobodys", Role: domain.OrgRoleAdmin}); err == nil {
		t.Fatal("a member was added with no one named as adding them")
	}
	if p.member(grantsOrg, "nobodys") {
		t.Fatal("the refused add left a membership")
	}
}
