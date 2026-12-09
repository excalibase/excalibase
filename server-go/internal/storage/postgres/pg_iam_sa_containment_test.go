//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An account is given what its giver holds and no more, as a person is.
func TestAdminCannotGiveAServiceAccountMoreThanTheyHold(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	beyond := env.ownerPolicy("beyond", selfOnlyDocument)
	within := env.ownerPolicy("within", appGetDocument)
	wantRefusal(t, "attach beyond the admin", env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(beyond), iam.ScopeAll)), storage.ErrBeyondActor)
	env.wantHeld(account)
	if err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(within), iam.ScopeAll)); err != nil {
		t.Fatalf("attach within the admin: %v", err)
	}
	env.mustAttachAccount(account, customOf(beyond), iam.ScopeAll)
	wantRefusal(t, "detach beyond the admin", env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(beyond), iam.ScopeAll)), storage.ErrBeyondActor)
	env.wantHeld(account, within+":*", beyond+":*")
}

func TestOwnerGivesAServiceAccountWhatAnAdminMayNot(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	beyond := env.ownerPolicy("beyond", selfOnlyDocument)
	if err := env.attachAccount(account, customOf(beyond), iam.ScopeAll); err != nil {
		t.Fatalf("an Owner gives it: %v", err)
	}
	if err := env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(env.owner, account, customOf(beyond), iam.ScopeAll)); err != nil {
		t.Fatalf("an Owner takes it: %v", err)
	}
}

func TestAdminCannotGiveAServiceAccountWhatTheirOwnDenyForbids(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	env.mustAttach(admin, customOf(env.ownerPolicy("denier", denyDeployInB)), iam.ScopeAll)
	err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(env.ownerPolicy("deploy-b", allowDeployInB)), iam.ScopeAll))
	wantRefusal(t, "attach of what the admin is denied", err, storage.ErrBeyondActor)
}

// A deny an Owner put on an account is lifted by an Owner only; an Admin may put one on.
func TestAdminCannotLiftADenyFromAServiceAccount(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	denier := env.ownerPolicy("denier", denyDeployInB)
	adminsDenier := env.ownerPolicy("admins-denier", denyDeployInB+"")
	env.mustAttachAccount(account, customOf(denier), iam.ScopeAll)
	wantRefusal(t, "detach of a deny", env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(denier), iam.ScopeAll)), storage.ErrOwnerOnly)
	env.wantHeld(account, denier+":*")
	if err := env.store.AttachServiceAccountPolicy(env.ctx(), env.accountChange(admin, account, customOf(adminsDenier), iam.ScopeAll)); err != nil {
		t.Fatalf("an admin may put a deny on: %v", err)
	}
	if err := env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(env.owner, account, customOf(denier), iam.ScopeAll)); err != nil {
		t.Fatalf("an Owner lifts the deny: %v", err)
	}
}

// Editing a deny-bearing policy an account holds is for an Owner, as it is for a person's.
func TestAdminCannotEditADenyAServiceAccountHolds(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	denier := env.ownerPolicy("denier", denyDeployInB)
	env.mustAttachAccount(account, customOf(denier), iam.ScopeAll)
	elsewhere := []byte(`{"version":1,"statements":[{"effect":"deny","actions":["app:Deploy"],"resources":["project/prj-zzz/*"]}]}`)
	_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: denier}, elsewhere)
	wantRefusal(t, "edit of a held deny", err, storage.ErrOwnerOnly)
	if _, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: env.owner, PolicyID: denier}, elsewhere); err != nil {
		t.Fatalf("an Owner edits it: %v", err)
	}
}
