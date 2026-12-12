//go:build integration

package postgres

import (
	"context"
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
		p.must(p.store.CreateUser(credgen.Unchecked(context.Background()), &domain.User{ID: id, Username: id, Email: id + "@example.test", PasswordHash: "x", Role: "user", Active: true}))
	}
}

func (p emailChangeProbe) addMember(orgID, userID, role, by string) {
	p.t.Helper()
	p.must(p.store.AddOrgMember(credgen.Unchecked(context.Background()), &domain.OrgMember{OrgID: orgID, UserID: userID, Role: role, AddedBy: by}))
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
	_, err := p.store.ConfirmStudioEmailChange(credgen.Unchecked(context.Background()), userID, "hash-"+userID, "revert-"+userID, p.now)
	p.must(err)
}

func (p emailChangeProbe) undo(userID string) *domain.StudioEmailRevert {
	p.t.Helper()
	undone, err := p.store.RevertStudioEmailChange(credgen.Unchecked(context.Background()), "revert-"+userID, "unusable", p.now.Add(time.Hour))
	p.must(err)
	return undone
}

// Every way the mover can give someone a membership or more access, without an
// invite, is taken back by the undo; what others granted, and what the account
// granted before the cut-off, stays.
func TestUndo_TakesBackMembersAndGrantsTheMoverGaveDirectly(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(context.Background())
	p.people("partner", "added", "promoted", "attached", "earlier", "by-other")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	p.addMember(grantsOrg, "mail-b", domain.OrgRoleAdmin, "mail-a")
	p.addMember(grantsOrg, "partner", domain.OrgRoleViewer, "mail-a")
	p.addMember(grantsOrg, "promoted", domain.OrgRoleViewer, "mail-a")
	p.addMember(grantsOrg, "attached", domain.OrgRoleViewer, "mail-a")
	p.addMember(grantsOrg, "earlier", domain.OrgRoleViewer, "mail-a")
	for _, id := range []string{"mail-b", "partner", "promoted", "attached", "earlier"} {
		p.backdate(id, p.now.Add(-time.Hour))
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
	if p.member(grantsOrg, "added") {
		t.Fatal("a member the mover added directly stayed in after the undo")
	}
	if role := p.roleIn(grantsOrg, "promoted"); role != domain.OrgRoleViewer {
		t.Fatalf("a member the mover promoted through IAM kept role %q", role)
	}
	if role := p.roleIn(grantsOrg, "partner"); role != domain.OrgRoleViewer {
		t.Fatalf("a member the mover promoted kept role %q", role)
	}
	if n := p.attachments(grantsOrg, "attached"); n != 0 {
		t.Fatalf("%d attachments the mover gave stayed", n)
	}
	if undone.MembersRemoved != 1 {
		t.Fatalf("members removed = %d", undone.MembersRemoved)
	}
	if !p.member(grantsOrg, "by-other") || p.roleIn(grantsOrg, "earlier") != domain.OrgRoleDeveloper || p.roleIn(grantsOrg, "mail-b") != domain.OrgRoleAdmin {
		t.Fatal("the undo took back what another member granted, or what the account granted before the cut-off")
	}
	if p.roleIn(grantsOrg, "mail-a") != domain.OrgRoleOwner {
		t.Fatal("the undo took the account's own membership")
	}
}

// Project members the mover added, and project roles the mover raised, go back too.
func TestUndo_TakesBackProjectMembersAndRolesTheMoverGave(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := credgen.Unchecked(context.Background())
	first, _, added := twoDatabases(t, p.store, "org-p")
	p.people("raised")
	for _, id := range []string{added, "raised"} {
		p.addMember("org-p", id, domain.OrgRoleViewer, "owner-org-p")
	}
	p.must(p.store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-p", UserID: "raised", Role: domain.ProjectRoleViewer, AddedBy: "owner-org-p"}))
	p.backdate("raised", p.now.Add(-time.Hour))

	p.moveAddress("mail-a")
	p.must(p.store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-p", UserID: added, Role: domain.ProjectRoleAdmin, AddedBy: "mail-a"}))
	p.must(p.store.UpdateProjectMemberRole(ctx, first, "raised", domain.ProjectRoleAdmin, "mail-a"))

	p.undo("mail-a")
	if role := p.projectRole(first, added); role != "" {
		t.Fatalf("a project member the mover added kept role %q", role)
	}
	if role := p.projectRole(first, "raised"); role != domain.ProjectRoleViewer {
		t.Fatalf("a project member the mover raised kept role %q", role)
	}
	if !p.member("org-p", added) {
		t.Fatal("the undo removed an org membership someone else granted")
	}
}

// The mover may have stolen a session long before asking for the change: the
// cut-off is the oldest session or token the undo ends, when that is earlier.
func TestUndo_CutOffIsTheOldestTokenItEnds(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.people("thief", "old-friend")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	p.file(`INSERT INTO access_tokens (token_hash, token_prefix, user_id, name, scopes, created_at) VALUES ('stolen', 'x', 'mail-a', 's', 'session', $1)`, p.now.Add(-2*time.Hour))
	p.addMember(grantsOrg, "old-friend", domain.OrgRoleDeveloper, "mail-a")
	p.backdate("old-friend", p.now.Add(-3*time.Hour))
	p.addMember(grantsOrg, "thief", domain.OrgRoleAdmin, "mail-a")
	p.backdate("thief", p.now.Add(-time.Hour))
	p.enrol("mail-a", p.now.Add(-time.Hour))
	p.invite("mail-a", "early@example.test", p.now.Add(-time.Hour))
	p.drain("drain-early", "mail-a", p.now.Add(-time.Hour))

	p.moveAddress("mail-a")
	undone := p.undo("mail-a")
	if p.member(grantsOrg, "thief") || !undone.SecondStepRemoved || p.openInvites("early@example.test") != 0 || p.drains("drain-early") != 0 {
		t.Fatalf("what the mover did with the stolen session before asking survived: member=%v %+v", p.member(grantsOrg, "thief"), undone)
	}
	if !p.member(grantsOrg, "old-friend") {
		t.Fatal("a member added before the oldest token was removed")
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
		p.must(p.store.RecordSDKKeyMade(credgen.Unchecked(context.Background()), domain.SDKKeyMade{ProjectID: "proj-" + org, OrgSlug: org, KeyID: keyID, CreatedBy: "accomplice"}))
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
	ctx := credgen.Unchecked(context.Background())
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
	p.drain("drain-before", "mail-a", p.now.Add(-time.Hour))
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

	undo, err := p.store.db.BeginTx(context.Background(), nil)
	p.must(err)
	defer func() { _ = undo.Rollback() }()
	_, err = undo.Exec(`UPDATE users SET credential_generation = credential_generation + 1, email = 'undo-' || email WHERE id = 'mail-a'`)
	p.must(err)

	accepted := make(chan error, 1)
	go func() {
		_, err := p.store.AcceptPendingInvite(credgen.Unchecked(context.Background()), "inv-race", "joiner", p.now)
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
	ctx := credgen.Unchecked(context.Background())
	p.people("nobodys")
	seedOrgWithOwner(t, p.store, grantsOrg, "mail-a")
	if err := p.store.AddOrgMember(ctx, &domain.OrgMember{OrgID: grantsOrg, UserID: "nobodys", Role: domain.OrgRoleAdmin}); err == nil {
		t.Fatal("a member was added with no one named as adding them")
	}
	if p.member(grantsOrg, "nobodys") {
		t.Fatal("the refused add left a membership")
	}
}
