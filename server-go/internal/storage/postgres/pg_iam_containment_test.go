//go:build integration

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	selfOnlyDocument      = `{"version":1,"statements":[{"effect":"allow","actions":["self:Get"],"resources":["*"]}]}`
	appGetDocument        = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`
	appGetAndSelfDocument = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get","self:Get"],"resources":["*"]}]}`
	denyDeployInB         = `{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["project/prj-b/*"]}]}`
	allowDeployInB        = `{"version":1,"statements":[{"effect":"allow","actions":["app:Deploy"],"resources":["project/prj-b/*"]}]}`
)

func (e *iamEnv) ownerPolicy(name, document string) string {
	e.t.Helper()
	created, err := e.policyAs(e.owner, name, document)
	if err != nil {
		e.t.Fatalf("create %s: %v", name, err)
	}
	return created.ID
}

// admin is a person who holds AdminAccess through their member row.
func (e *iamEnv) admin(id string) string { return e.member(id, domain.OrgRoleAdmin) }

func TestAdminCannotGiveMoreThanTheyHold(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	beyond := env.ownerPolicy("beyond", selfOnlyDocument)
	for name, to := range map[string]string{"to someone else": target, "to themselves": admin} {
		wantRefusal(t, "attach "+name, env.attachAs(admin, to, customOf(beyond), iam.ScopeAll), storage.ErrBeyondActor)
	}
	if _, err := env.policyAs(admin, "mine", selfOnlyDocument); !errors.Is(err, storage.ErrBeyondActor) {
		t.Fatalf("create of a policy the admin could not hold = %v", err)
	}
	wantAttachments(t, env.store, writeOrgID, target, mirrorOf(developerPolicy))
	if err := env.attachAs(env.owner, target, customOf(beyond), iam.ScopeAll); err != nil {
		t.Fatalf("an owner gives what an admin may not: %v", err)
	}
}

func TestDeveloperCannotChangeAnyone(t *testing.T) {
	env := newIAMEnv(t)
	developer := env.member("u-dev", domain.OrgRoleDeveloper)
	target := env.member("u-other", domain.OrgRoleViewer)
	plain := env.ownerPolicy("plain", appGetDocument)
	env.mustAttach(target, customOf(plain), iam.ScopeAll)
	wantRefusal(t, "attach", env.attachAs(developer, target, customOf(env.ownerPolicy("second", appGetDocument)), iam.ScopeAll), storage.ErrActorNotAllowed)
	wantRefusal(t, "detach", env.store.DetachPolicy(env.ctx(), env.attachment(developer, target, customOf(plain), iam.ScopeAll)), storage.ErrActorNotAllowed)
	_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: developer, PolicyID: plain}, []byte(appGetDocument))
	wantRefusal(t, "edit", err, storage.ErrActorNotAllowed)
	_, err = env.policyAs(developer, "by-dev", appGetDocument)
	wantRefusal(t, "create", err, storage.ErrActorNotAllowed)
}

func TestAdminCannotDetachBeyondTheirHold(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	beyond := env.ownerPolicy("beyond", selfOnlyDocument)
	env.mustAttach(target, customOf(beyond), iam.ScopeAll)
	wantRefusal(t, "detach of a policy the admin does not hold", env.store.DetachPolicy(env.ctx(), env.attachment(admin, target, customOf(beyond), iam.ScopeAll)), storage.ErrBeyondActor)
	wantAttachments(t, env.store, writeOrgID, target, mirrorOf(developerPolicy), iamSource+":"+beyond+":*")
}

func TestAdminCannotRemoveTheirOwnDeny(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	denier := env.ownerPolicy("denier", denyDeployInB)
	env.mustAttach(admin, customOf(denier), iam.ScopeAll)
	wantRefusal(t, "self detach of a deny", env.store.DetachPolicy(env.ctx(), env.attachment(admin, admin, customOf(denier), iam.ScopeAll)), storage.ErrDenyOwnRemoval)
	wantAttachments(t, env.store, writeOrgID, admin, iamSource+":"+denier+":*", iamSource+":"+adminPolicy+":*")
	if err := env.store.DetachPolicy(env.ctx(), env.attachment(env.owner, admin, customOf(denier), iam.ScopeAll)); err != nil {
		t.Fatalf("an owner lifts the deny: %v", err)
	}
}

func TestAdminCannotLiftADenyAnOwnerPutOnSomeoneElse(t *testing.T) {
	env := newIAMEnv(t)
	adminA := env.admin("u-adm-a")
	adminB := env.admin("u-adm-b")
	denier := env.ownerPolicy("denier", denyDeployInB)
	env.mustAttach(adminB, customOf(denier), iam.ScopeAll)
	wantRefusal(t, "detach of an owner's deny from another admin", env.store.DetachPolicy(env.ctx(), env.attachment(adminA, adminB, customOf(denier), iam.ScopeAll)), storage.ErrOwnerOnly)
	wantAttachments(t, env.store, writeOrgID, adminB, iamSource+":"+denier+":*", iamSource+":"+adminPolicy+":*")
	elsewhere := []byte(`{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["project/prj-zzz/*"]}]}`)
	_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: adminA, PolicyID: denier}, elsewhere)
	wantRefusal(t, "edit of a held deny to an unrelated resource", err, storage.ErrOwnerOnly)
	wantRefusal(t, "delete of a held deny", env.store.DeletePolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: adminA, PolicyID: denier}), storage.ErrPolicyAttached)
	if _, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: env.owner, PolicyID: denier}, elsewhere); err != nil {
		t.Fatalf("an owner edits the deny: %v", err)
	}
	if err := env.store.DetachPolicy(env.ctx(), env.attachment(env.owner, adminB, customOf(denier), iam.ScopeAll)); err != nil {
		t.Fatalf("an owner lifts the deny: %v", err)
	}
}

func TestAdminMayEditADenyNobodyHolds(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	free := env.ownerPolicy("free", denyDeployInB)
	elsewhere := []byte(`{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["project/prj-zzz/*"]}]}`)
	if _, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: free}, elsewhere); err != nil {
		t.Fatalf("a deny with no holders is the admin's to edit: %v", err)
	}
}

func TestAdminCannotGiveWhatTheirOwnDenyForbids(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	env.mustAttach(admin, customOf(env.ownerPolicy("denier", denyDeployInB)), iam.ScopeAll)
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	err := env.attachAs(admin, target, customOf(env.ownerPolicy("deploy-b", allowDeployInB)), iam.ScopeAll)
	wantRefusal(t, "attach of what the admin is denied", err, storage.ErrBeyondActor)
	wantRefusal(t, "self attach of what the admin is denied", env.attachAs(admin, admin, customOf(env.ownerPolicy("again", allowDeployInB)), iam.ScopeAll), storage.ErrBeyondActor)
}

func TestAdminCannotWidenAPolicyTheyHold(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	mine := env.ownerPolicy("mine", appGetDocument)
	env.mustAttach(admin, customOf(mine), iam.ScopeAll)
	change := storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: mine}
	_, err := env.store.EditPolicy(env.ctx(), change, []byte(appGetAndSelfDocument))
	wantRefusal(t, "edit that widens the admin's own access", err, storage.ErrBeyondActor)
	if _, err := env.store.EditPolicy(env.ctx(), change, []byte(appGetDocument)); err != nil {
		t.Fatalf("an edit within what the admin holds: %v", err)
	}
	other := env.ownerPolicy("other", appGetDocument)
	env.mustAttach(env.member("u-v", domain.OrgRoleViewer), customOf(other), iam.ScopeAll)
	_, err = env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: other}, []byte(appGetAndSelfDocument))
	wantRefusal(t, "edit that widens someone else's access", err, storage.ErrBeyondActor)
	given := env.ownerPolicy("given", selfOnlyDocument)
	env.mustAttach(admin, customOf(given), iam.ScopeAll)
	_, err = env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: given}, []byte(selfOnlyDocument))
	wantRefusal(t, "an edit that keeps power the admin only holds through the policy itself", err, storage.ErrBeyondActor)
	owned := storage.PolicyChange{OrgID: writeOrgID, ActorID: env.owner, PolicyID: mine}
	if _, err := env.store.EditPolicy(env.ctx(), owned, []byte(appGetAndSelfDocument)); err != nil {
		t.Fatalf("an owner may widen it: %v", err)
	}
}

func TestAdminHoldingADenyCannotEditThePolicyThatDeniesThem(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	denier := env.ownerPolicy("denier", denyDeployInB)
	env.mustAttach(admin, customOf(denier), iam.ScopeAll)
	_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: denier},
		[]byte(`{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["project/prj-zzz/*"]}]}`))
	wantRefusal(t, "edit of the deny that applies to the editor", err, storage.ErrActorNotAllowed)
}

func TestAttachToSomeoneWhoNeverAcceptedIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	stranger := env.outsider("u-stranger")
	for name, ref := range map[string]storage.PolicyRef{"managed": managedOf(viewerPolicy), "custom": customOf(env.ownerPolicy("plain", appGetDocument))} {
		wantRefusal(t, name+" attach to a non-member", env.attachAs(env.owner, stranger, ref, iam.ScopeAll), storage.ErrOrgMemberNotFound)
	}
	wantAttachments(t, env.store, writeOrgID, stranger)
}

func TestAcceptingAnInviteKeepsWhatAnExistingHolderHolds(t *testing.T) {
	env := newIAMEnv(t)
	person := env.rowTwoPerson("u-held")
	before := attachmentsOf(t, env.store, writeOrgID, person)
	hash := "hash-held"
	invite := &domain.PendingInvite{OrgID: writeOrgID, Email: "held@test.com", Role: domain.OrgRoleViewer, InvitedBy: env.owner,
		TokenHash: hash, ExpiresAt: &domain.FlexTime{Time: time.Now().Add(time.Hour)}}
	if err := env.store.CreatePendingInvite(env.ctx(), invite); err != nil {
		t.Fatal(err)
	}
	_, err := env.store.AcceptPendingInvite(env.ctx(), hash, person, time.Now())
	wantRefusal(t, "accept by someone who holds attachments", err, storage.ErrAlreadyOrgMember)
	got := attachmentsOf(t, env.store, writeOrgID, person)
	if len(got) != len(before) || env.rowRole(person) != "" {
		t.Fatalf("accepting changed what the person holds: before %v, after %v, row %q", before, got, env.rowRole(person))
	}
}
