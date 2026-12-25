//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The right to change an account's policies is iam:UpdateMember, held as of now: an Admin has it, the rungs
// below do not, and neither does someone outside the org.
func TestServiceAccountPolicyChangeNeedsTheRight(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	custom := env.policy("deploys", false)
	actors := map[string]struct {
		id      string
		allowed bool
	}{
		"admin":     {env.member("u-adm", domain.OrgRoleAdmin), true},
		"developer": {env.member("u-dev", domain.OrgRoleDeveloper), false},
		"viewer":    {env.member("u-view", domain.OrgRoleViewer), false},
		"outsider":  {env.outsider("u-out"), false},
		"nobody":    {"u-ghost", false},
	}
	for name, actor := range actors {
		err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(actor.id, account, customOf(custom), iam.ScopeAll))
		if actor.allowed {
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			env.mustDetachAccount(account, customOf(custom), iam.ScopeAll)
			continue
		}
		wantRefusal(t, name+" attaching", err, storage.ErrActorNotAllowed)
		env.mustAttachAccount(account, customOf(custom), iam.ScopeAll)
		wantRefusal(t, name+" detaching", env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(actor.id, account, customOf(custom), iam.ScopeAll)), storage.ErrActorNotAllowed)
		env.mustDetachAccount(account, customOf(custom), iam.ScopeAll)
	}
}

// An Admin whose attachments deny iam:UpdateMember is refused, and one who holds the right through attachments only is not.
func TestServiceAccountPolicyChangeReadsTheActorsAttachments(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	custom := env.policy("deploys", false)
	denied := env.member("u-denied", domain.OrgRoleAdmin)
	denier, err := env.policyAs(env.owner, "deny-update", `{"version":1,"statements":[{"effect":"deny","actions":["iam:UpdateMember"],"resources":["*"]}]}`)
	if err != nil {
		t.Fatal(err)
	}
	env.mustAttach(denied, customOf(denier.ID), iam.ScopeAll)
	wantRefusal(t, "a denied admin", env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(denied, account, customOf(custom), iam.ScopeAll)), storage.ErrActorNotAllowed)
	rowless := env.rowTwoPerson("u-rowless")
	if err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(rowless, account, customOf(custom), iam.ScopeAll)); err != nil {
		t.Fatalf("an admin through attachments only: %v", err)
	}
}

// The demotion of an Admin commits while the Admin's request waits: the request is decided on the right held now.
func TestDemotedAdminsServiceAccountChangeIsRefusedInsideTheTransaction(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	account := env.account("deployer")
	demotion := env.mustBegin()
	if _, err := demotion.Exec(updateRoleSQL, domain.OrgRoleViewer, writeOrgID, admin); err != nil {
		t.Fatal(err)
	}
	attach := goRun(func() error {
		return env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, managedOf(viewerPolicy), iam.ScopeAll))
	})
	attach.settle(t, env.store)
	mustCommit(t, demotion)
	wantRefusal(t, "attach by the demoted admin", attach.result(), storage.ErrActorNotAllowed)
	env.wantHeld(account)
}

// Owner-level access is granted, detached and edited around by an Owner only: the plan lets an account hold
// OwnerAccess (2.1 only bars it from being the accountable or the last Owner), so the rule is the one a person has.
func TestServiceAccountOwnerLevelChangesAreForAnOwner(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	account := env.account("almighty")
	everything, err := env.policyAs(env.owner, "everything", everythingDocument)
	if err != nil {
		t.Fatal(err)
	}
	orgDelete, err := env.policyAs(env.owner, "org-delete", orgDeleteDocument)
	if err != nil {
		t.Fatal(err)
	}
	harmless := env.policy("harmless", false)
	for name, ref := range map[string]storage.PolicyRef{
		"OwnerAccess":                  managedOf(ownerPolicy),
		"a policy allowing anything":   customOf(everything.ID),
		"a policy allowing org:Delete": customOf(orgDelete.ID),
	} {
		wantRefusal(t, "admin attaching "+name, env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, ref, iam.ScopeAll)), storage.ErrOwnerOnly)
		env.wantHeld(account)
	}
	env.mustAttachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
	wantRefusal(t, "admin detaching OwnerAccess", env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, managedOf(ownerPolicy), iam.ScopeAll)), storage.ErrOwnerOnly)
	wantRefusal(t, "admin adding to an owner-level account", env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(harmless), iam.ScopeAll)), storage.ErrOwnerOnly)
	wantRefusal(t, "admin replacing OwnerAccess", env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, managedOf(viewerPolicy), iam.ScopeAll)), storage.ErrOwnerOnly)
	env.wantHeld(account, ownerPolicy+":*")
	env.mustDetachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
	if err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, managedOf(adminPolicy), iam.ScopeAll)); err != nil {
		t.Fatalf("admin attaching AdminAccess: %v", err)
	}
	if err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(harmless), projectScope)); err != nil {
		t.Fatalf("admin attaching a harmless policy: %v", err)
	}
}

// A policy an owner-level account holds is edited by an Owner only; one nobody owner-level holds, by an Admin.
func TestPolicyEditSeesServiceAccountHolders(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	almighty, humble := env.account("almighty"), env.account("humble")
	shared, quiet := env.policy("shared", false), env.policy("quiet", false)
	env.mustAttachAccount(almighty, customOf(shared), iam.ScopeAll)
	env.mustAttachAccount(almighty, managedOf(ownerPolicy), iam.ScopeAll)
	env.mustAttachAccount(humble, customOf(quiet), iam.ScopeAll)
	const edited = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get","app:List"],"resources":["*"]}]}`
	adminEdits := func(policy string) error {
		_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: policy}, []byte(edited))
		return err
	}
	wantRefusal(t, "admin editing a policy an owner-level account holds", adminEdits(shared), storage.ErrOwnerOnly)
	if err := adminEdits(quiet); err != nil {
		t.Fatalf("admin editing a policy a humble account holds: %v", err)
	}
	if _, err := env.store.EditPolicy(env.ctx(), env.policyChange(shared), []byte(edited)); err != nil {
		t.Fatalf("an Owner editing it: %v", err)
	}
}

func TestPolicyDeleteSeesServiceAccountHolders(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("holder")
	held := env.policy("held", true)
	env.mustAttachAccount(account, customOf(held), iam.ScopeAll)
	wantRefusal(t, "delete of a held policy", env.store.DeletePolicy(env.ctx(), env.policyChange(held)), storage.ErrPolicyAttached)
	env.mustDetachAccount(account, customOf(held), iam.ScopeAll)
	if err := env.store.DeletePolicy(env.ctx(), env.policyChange(held)); err != nil {
		t.Fatalf("delete after the detach: %v", err)
	}
}
