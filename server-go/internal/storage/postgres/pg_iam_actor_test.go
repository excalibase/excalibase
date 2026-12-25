//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	everythingDocument = `{"version":1,"statements":[{"effect":"allow","actions":["*"],"resources":["*"]}]}`
	orgDeleteDocument  = `{"version":1,"statements":[{"effect":"allow","actions":["org:Delete"],"resources":["project/prj-a/*"]}]}`
)

func (e *iamEnv) policyAs(actor, name, document string) (*storage.IAMPolicy, error) {
	return e.store.CreatePolicy(e.ctx(), storage.PolicyDraft{OrgID: writeOrgID, Name: name, Document: []byte(document), CreatedBy: actor})
}

func (e *iamEnv) attachAs(actor, user string, ref storage.PolicyRef, scope string) error {
	return e.store.AttachPolicy(e.ctx(), e.attachment(actor, user, ref, scope))
}

func wantRefusal(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

// An Admin is demoted and the demotion commits while the Admin's own request waits: the request
// is decided on the right the Admin holds now.
func TestDemotedAdminsRequestIsRefusedInsideTheTransaction(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	extra := env.policy("extra", false)
	env.mustAttach(target, customOf(extra), projectScope)
	demotion := env.mustBegin()
	if _, err := demotion.Exec(`UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`, domain.OrgRoleViewer, writeOrgID, admin); err != nil {
		t.Fatal(err)
	}
	detach := goRun(func() error {
		return env.store.DetachPolicy(env.ctx(), env.attachment(admin, target, customOf(extra), projectScope))
	})
	detach.settle(t, env.store)
	mustCommit(t, demotion)
	wantRefusal(t, "detach by the demoted admin", detach.result(), storage.ErrActorNotAllowed)
	wantAttachments(t, env.store, writeOrgID, target, mirrorOf(developerPolicy), iamSource+":"+extra+":"+projectScope)
}

// The same, for an actor who holds the right through attachments only and loses it meanwhile.
func TestRowlessAdminsRequestIsRefusedAfterTheirAdminAccessIsDetached(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.rowTwoPerson("u-rowless")
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	if err := env.attachAs(admin, target, customOf(env.policy("extra", false)), projectScope); err != nil {
		t.Fatalf("a rowless admin holds the right: %v", err)
	}
	env.mustDetach(admin, managedOf(adminPolicy), iam.ScopeAll)
	wantRefusal(t, "attach by a person who lost AdminAccess", env.attachAs(admin, target, customOf(env.policy("more", false)), projectScope), storage.ErrActorNotAllowed)
}

func TestActorWhoLacksTheRightIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	extra := env.policy("extra", false)
	for name, actor := range map[string]string{
		"viewer":                 env.member("u-viewer", domain.OrgRoleViewer),
		"developer":              env.member("u-developer", domain.OrgRoleDeveloper),
		"person with no access":  env.outsider("u-nobody"),
		"user that is not there": "u-missing",
		"nobody":                 "",
	} {
		wantRefusal(t, "attach by a "+name, env.attachAs(actor, target, customOf(extra), projectScope), storage.ErrActorNotAllowed)
		wantRefusal(t, "role change by a "+name, env.store.ChangePrincipalRole(env.ctx(), env.change(actor, target), domain.OrgRoleViewer), storage.ErrActorNotAllowed)
		wantRefusal(t, "removal by a "+name, env.store.RemovePrincipal(env.ctx(), env.change(actor, target)), storage.ErrActorNotAllowed)
	}
	wantAttachments(t, env.store, writeOrgID, target, mirrorOf(developerPolicy))
}

func TestActorMayActOnThemselves(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	extra := env.policy("extra", false)
	if err := env.attachAs(admin, admin, customOf(extra), projectScope); err != nil {
		t.Fatalf("an admin attaching to themselves = %v", err)
	}
	if err := env.store.DetachPolicy(env.ctx(), env.attachment(admin, admin, customOf(extra), projectScope)); err != nil {
		t.Fatalf("an admin detaching from themselves = %v", err)
	}
	viewer := env.member("u-viewer", domain.OrgRoleViewer)
	wantRefusal(t, "a viewer acting on themselves", env.attachAs(viewer, viewer, customOf(extra), projectScope), storage.ErrActorNotAllowed)
}

// The engine decides, so a deny on database:Delete does not take iam:UpdateMember away, while the
// narrow rule for policy writes does refuse a person who holds any deny.
func TestEngineAnswersForMemberChangesAndANarrowRuleForPolicyWrites(t *testing.T) {
	env := newIAMEnv(t)
	denied := env.rowTwoPerson("u-denied")
	target := env.member("u-dev", domain.OrgRoleDeveloper)
	if err := env.attachAs(denied, target, customOf(env.policy("extra", false)), projectScope); err != nil {
		t.Fatalf("a rowless admin whose deny covers another action = %v", err)
	}
	_, err := env.policyAs(denied, "by-denied", allowDocument)
	wantRefusal(t, "policy create by a person holding a deny", err, storage.ErrActorNotAllowed)
}

func TestPolicyWritesCheckTheActor(t *testing.T) {
	env := newIAMEnv(t)
	viewer := env.member("u-viewer", domain.OrgRoleViewer)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	_, err := env.policyAs(viewer, "by-viewer", allowDocument)
	wantRefusal(t, "create by a viewer", err, storage.ErrActorNotAllowed)
	created, err := env.policyAs(admin, "by-admin", allowDocument)
	if err != nil {
		t.Fatalf("create by an admin = %v", err)
	}
	as := func(actor string) storage.PolicyChange {
		return storage.PolicyChange{OrgID: writeOrgID, ActorID: actor, PolicyID: created.ID}
	}
	_, err = env.store.EditPolicy(env.ctx(), as(viewer), []byte(allowDocument))
	wantRefusal(t, "edit by a viewer", err, storage.ErrActorNotAllowed)
	wantRefusal(t, "delete by a viewer", env.store.DeletePolicy(env.ctx(), as(viewer)), storage.ErrActorNotAllowed)
	if _, err = env.store.EditPolicy(env.ctx(), as(admin), []byte(allowDocument)); err != nil {
		t.Fatalf("edit by an admin = %v", err)
	}
	if err = env.store.DeletePolicy(env.ctx(), as(admin)); err != nil {
		t.Fatalf("delete by an admin = %v", err)
	}
}

// Anything that reaches owner level, or touches someone who holds it, is for an Owner.
func TestOwnerLevelChangesAreForAnOwner(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	dev := env.member("u-dev", domain.OrgRoleDeveloper)
	everything, err := env.policyAs(env.owner, "everything", everythingDocument)
	if err != nil {
		t.Fatal(err)
	}
	orgDelete, err := env.policyAs(env.owner, "org-delete", orgDeleteDocument)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.policyAs(admin, "admin-everything", everythingDocument)
	wantRefusal(t, "an admin creating a policy that allows *", err, storage.ErrOwnerOnly)
	wantRefusal(t, "OwnerAccess at one project to themselves", env.attachAs(admin, admin, managedOf(ownerPolicy), projectScope), storage.ErrOwnerOnly)
	wantRefusal(t, "a * policy to themselves", env.attachAs(admin, admin, customOf(everything.ID), iam.ScopeAll), storage.ErrOwnerOnly)
	wantRefusal(t, "a policy with org:Delete to a developer", env.attachAs(admin, dev, customOf(orgDelete.ID), projectScope), storage.ErrOwnerOnly)
	if err := env.attachAs(env.owner, dev, customOf(orgDelete.ID), projectScope); err != nil {
		t.Fatalf("an owner granting owner-level access = %v", err)
	}
	wantRefusal(t, "detaching owner-level access", env.store.DetachPolicy(env.ctx(), env.attachment(admin, dev, customOf(orgDelete.ID), projectScope)), storage.ErrOwnerOnly)
	other := env.policy("other", false)
	wantRefusal(t, "any change to someone who holds owner-level access", env.attachAs(admin, dev, customOf(other), projectScope), storage.ErrOwnerOnly)
}

func TestPolicyEditsReachingOwnerLevelAreForAnOwner(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	boss := env.member("u-boss", domain.OrgRoleOwner)
	held := env.policy("held", false)
	mine := env.policy("mine", false)
	env.mustAttach(boss, customOf(held), projectScope)
	if err := env.attachAs(admin, admin, customOf(mine), projectScope); err != nil {
		t.Fatal(err)
	}
	edit := func(actor, id, document string) error {
		_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: actor, PolicyID: id}, []byte(document))
		return err
	}
	wantRefusal(t, "an admin widening a policy they hold to *", edit(admin, mine, everythingDocument), storage.ErrOwnerOnly)
	wantRefusal(t, "an admin editing a policy an owner holds", edit(admin, held, allowDocument), storage.ErrOwnerOnly)
	if err := edit(env.owner, held, allowDocument); err != nil {
		t.Fatalf("an owner editing the policy an owner holds = %v", err)
	}
	if err := edit(admin, mine, allowDocument); err != nil {
		t.Fatalf("an admin editing a plain policy they hold = %v", err)
	}
}

// A holder reaches owner level by OwnerAccess at one project or by a custom policy that names an owner-only
// action, not only by OwnerAccess at *. Editing a policy such a person holds is for an Owner.
func TestPolicyEditsAreForAnOwnerWhenAnyHolderReachesOwnerLevel(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	edit := func(id string) error {
		_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: id}, []byte(allowDocument))
		return err
	}
	viaManaged := env.member("u-q-managed", domain.OrgRoleViewer)
	env.mustAttach(viaManaged, managedOf(ownerPolicy), projectScope)
	shared := env.policy("shared-managed", false)
	env.mustAttach(viaManaged, customOf(shared), projectScope)
	wantRefusal(t, "a policy held by someone with OwnerAccess at a project", edit(shared), storage.ErrOwnerOnly)

	orgDelete, err := env.policyAs(env.owner, "org-delete", orgDeleteDocument)
	if err != nil {
		t.Fatal(err)
	}
	viaCustom := env.member("u-q-custom", domain.OrgRoleViewer)
	env.mustAttach(viaCustom, customOf(orgDelete.ID), projectScope)
	sharedToo := env.policy("shared-custom", false)
	env.mustAttach(viaCustom, customOf(sharedToo), projectScope)
	wantRefusal(t, "a policy held by someone with an owner-reaching custom policy", edit(sharedToo), storage.ErrOwnerOnly)

	ordinary := env.policy("ordinary", false) // a held deny is an owner's to change (refuseHeldDenyEdit)
	env.mustAttach(env.member("u-dev", domain.OrgRoleDeveloper), customOf(ordinary), projectScope)
	env.mustAttach(env.member("u-plain", domain.OrgRoleViewer), customOf(ordinary), projectScope)
	if _, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: ordinary}, []byte(allowDocument)); err != nil {
		t.Fatalf("an admin editing a policy held by ordinary people = %v", err)
	}
}

// Today's member handlers may demote the accountable owner while a second owner exists. The store does not
// then treat them as untouchable: the customer can make them an owner again, change them or remove them.
func TestDemotedAccountableOwnerCanBePutRight(t *testing.T) {
	env := newIAMEnv(t)
	boss := env.member("u-boss", domain.OrgRoleOwner)
	if err := env.store.UpdateOrgMemberRole(env.ctx(), env.change(boss, env.owner), domain.OrgRoleAdmin); err != nil {
		t.Fatalf("today's demotion = %v", err)
	}
	denier := env.policy("denier", true)
	if err := env.store.AttachPolicy(env.ctx(), env.attachment(boss, env.owner, customOf(denier), iam.ScopeAll)); err != nil {
		t.Fatalf("a deny on the demoted accountable owner = %v", err)
	}
	wantRefusal(t, "an owner role beside the deny", env.store.ChangePrincipalRole(env.ctx(), env.change(boss, env.owner), domain.OrgRoleOwner), storage.ErrAccountableOwner)
	if err := env.store.DetachPolicy(env.ctx(), env.attachment(boss, env.owner, customOf(denier), iam.ScopeAll)); err != nil {
		t.Fatalf("an owner lifting the deny = %v", err)
	}
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(boss, env.owner), domain.OrgRoleOwner); err != nil {
		t.Fatalf("making them an owner again = %v", err)
	}
	wantRefusal(t, "a deny on an accountable owner who holds the row",
		env.store.AttachPolicy(env.ctx(), env.attachment(boss, env.owner, customOf(denier), iam.ScopeAll)), storage.ErrAccountableOwner)
}
