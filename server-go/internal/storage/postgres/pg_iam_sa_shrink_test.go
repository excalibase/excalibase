//go:build integration

package postgres

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// keyIsLive reports whether the key still lets its holder act: made, not revoked, not expired.
func (e *iamEnv) keyIsLive(account, keyID string) bool {
	e.t.Helper()
	keys, err := e.store.ListServiceAccountKeys(e.ctx(), writeOrgID, account)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, key := range keys {
		if key.KeyID == keyID {
			return key.Status == domain.TokenStatusActive
		}
	}
	e.t.Fatalf("key %s not listed for %s", keyID, account)
	return false
}

// adminKeyOnDeveloperAccount is an Admin's key for an account that holds what a Developer holds, which an
// Admin holds too and a Viewer does not.
func (e *iamEnv) adminKeyOnDeveloperAccount() (admin, account, keyID string) {
	e.t.Helper()
	admin = e.admin("u-adm")
	account = e.account("deployer")
	e.mustAttachAccount(account, managedOf(developerPolicy), iam.ScopeAll)
	key, err := e.store.CreateServiceAccountKeyAs(e.ctx(), admin, e.keyDraft(account))
	if err != nil {
		e.t.Fatal(err)
	}
	return admin, account, key.KeyID
}

// A key whose maker is gone has nobody to be judged by, so it stops working with them.
func TestAKeyStopsWhenItsMakerIsDeleted(t *testing.T) {
	env := newIAMEnv(t)
	admin, account, keyID := env.adminKeyOnDeveloperAccount()
	if _, err := env.store.db.Exec(`DELETE FROM org_members WHERE user_id = $1`, admin); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.db.Exec(`DELETE FROM users WHERE id = $1`, admin); err != nil {
		t.Fatalf("delete the maker: %v", err)
	}
	if env.keyIsLive(account, keyID) {
		t.Fatal("a key whose maker was deleted is still live")
	}
	env.mustAttachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
}

func TestACreatedKeyNeedsAMaker(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	draft := env.keyDraft(account)
	draft.CreatedBy = ""
	_, err := env.store.CreateServiceAccountKey(env.ctx(), draft)
	wantRefusal(t, "a key with no maker", err, storage.ErrServiceAccountKeyShape)
}

// What a maker loses is lost by their keys that now go beyond them, in the same transaction as the change.
func TestAKeyIsRevokedWhenItsMakerLosesWhatItHolds(t *testing.T) {
	cases := map[string]func(env *iamEnv, admin string) error{
		"removed through IAM": func(env *iamEnv, admin string) error {
			return env.store.RemovePrincipal(env.ctx(), env.change(env.owner, admin))
		},
		"demoted through IAM": func(env *iamEnv, admin string) error {
			return env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, admin), domain.OrgRoleViewer)
		},
		"removed through the member route": func(env *iamEnv, admin string) error {
			return env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, admin))
		},
		"demoted through the member route": func(env *iamEnv, admin string) error {
			return env.store.UpdateOrgMemberRole(env.ctx(), env.change(env.owner, admin), domain.OrgRoleViewer)
		},
		"denied": func(env *iamEnv, admin string) error {
			return env.attach(admin, customOf(env.ownerPolicy("no-deploy-in-b", denyDeployInB)), iam.ScopeAll)
		},
	}
	for name, lose := range cases {
		t.Run(name, func(t *testing.T) {
			env := newIAMEnv(t)
			admin, account, keyID := env.adminKeyOnDeveloperAccount()
			if err := lose(env, admin); err != nil {
				t.Fatal(err)
			}
			if env.keyIsLive(account, keyID) {
				t.Fatal("the key outlived what its maker holds")
			}
		})
	}
}

func TestAKeyIsRevokedWhenAnEditShrinksWhatItsMakerHolds(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	makers := env.ownerPolicy("makers", selfOnlyDocument)
	env.mustAttach(admin, customOf(makers), iam.ScopeAll)
	env.mustAttachAccount(account, customOf(env.ownerPolicy("reads-self", selfOnlyDocument)), iam.ScopeAll)
	key, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(account))
	if err != nil {
		t.Fatal(err)
	}
	change := storage.PolicyChange{OrgID: writeOrgID, ActorID: env.owner, PolicyID: makers}
	if _, err := env.store.EditPolicy(env.ctx(), change, []byte(appGetAndSelfDocument)); err != nil {
		t.Fatal(err)
	}
	if !env.keyIsLive(account, key.KeyID) {
		t.Fatal("an edit that keeps what the maker needs revoked the key")
	}
	if _, err := env.store.EditPolicy(env.ctx(), change, []byte(appGetDocument)); err != nil {
		t.Fatal(err)
	}
	if env.keyIsLive(account, key.KeyID) {
		t.Fatal("the key outlived an edit that took its power from the maker")
	}
}

// A change that leaves the maker holding what the account holds, and a key of an Owner, are left alone.
func TestAKeyStaysWhileItsMakerStillHoldsEnough(t *testing.T) {
	env := newIAMEnv(t)
	admin, account, keyID := env.adminKeyOnDeveloperAccount()
	ownersKey, err := env.store.CreateServiceAccountKeyAs(env.ctx(), env.owner, env.keyDraft(account))
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, admin), domain.OrgRoleDeveloper); err != nil {
		t.Fatal(err)
	}
	if !env.keyIsLive(account, keyID) || !env.keyIsLive(account, ownersKey.KeyID) {
		t.Fatal("a key was revoked though its maker still holds what the account holds")
	}
}

// A person who is attached the policy after the edit read its holders, and who made a key meanwhile, is still judged.
func TestAnOwnersEditJudgesAHolderWhoAppearedAfterTheHoldersWereRead(t *testing.T) {
	env := newIAMEnv(t)
	maker := env.admin("u-adm")
	account := env.account("deployer")
	shared := env.ownerPolicy("shared", selfOnlyDocument)
	env.mustAttachAccount(account, customOf(env.ownerPolicy("reads-self", selfOnlyDocument)), iam.ScopeAll)
	var keyID string
	afterEditHoldersRead = func() {
		afterEditHoldersRead = func() {}
		env.mustAttach(maker, customOf(shared), iam.ScopeAll)
		key, err := env.store.CreateServiceAccountKeyAs(env.ctx(), maker, env.keyDraft(account))
		if err != nil {
			t.Error(err)
			return
		}
		keyID = key.KeyID
	}
	t.Cleanup(func() { afterEditHoldersRead = func() {} })
	change := storage.PolicyChange{OrgID: writeOrgID, ActorID: env.owner, PolicyID: shared}
	if _, err := env.store.EditPolicy(env.ctx(), change, []byte(appGetDocument)); err != nil {
		t.Fatal(err)
	}
	if keyID == "" || env.keyIsLive(account, keyID) {
		t.Fatal("the key outlived an edit that took its power from a holder the edit had not seen")
	}
}
