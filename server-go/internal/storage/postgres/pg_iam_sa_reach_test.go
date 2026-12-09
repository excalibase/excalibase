//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (e *iamEnv) keyDraft(account string) storage.ServiceAccountKeyDraft {
	e.t.Helper()
	key, err := auth.GenerateServiceAccountKey()
	if err != nil {
		e.t.Fatal(err)
	}
	return storage.ServiceAccountKeyDraft{OrgID: writeOrgID, ServiceAccountID: account, KeyID: key.KeyID,
		SecretHash: auth.HashAccessKeySecret(key.Secret), ExpiresAt: time.Now().Add(24 * time.Hour)}
}

// A key lets its holder act as the account, so the actor must hold all the account holds: an Admin does not
// make a key for an account that holds more than they do, and an Owner does.
func TestAdminCannotActForAServiceAccountThatHoldsMore(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	weak, strong, almighty := env.account("weak"), env.account("strong"), env.account("almighty")
	env.mustAttachAccount(weak, customOf(env.ownerPolicy("reads", appGetDocument)), iam.ScopeAll)
	env.mustAttachAccount(strong, customOf(env.ownerPolicy("beyond", selfOnlyDocument)), iam.ScopeAll)
	env.mustAttachAccount(almighty, managedOf(ownerPolicy), iam.ScopeAll)
	if _, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(weak)); err != nil {
		t.Fatalf("a key for an account within the admin's hold: %v", err)
	}
	_, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(strong))
	wantRefusal(t, "key for an account beyond the admin", err, storage.ErrBeyondActor)
	_, err = env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(almighty))
	wantRefusal(t, "key for an owner-level account", err, storage.ErrOwnerOnly)
	if _, err := env.store.CreateServiceAccountKeyAs(env.ctx(), env.owner, env.keyDraft(almighty)); err != nil {
		t.Fatalf("an Owner makes the key: %v", err)
	}
}

func TestReachRulesCoverRevokeDeleteDisableAndEnable(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("almighty")
	env.mustAttachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
	key, err := env.store.CreateServiceAccountKeyAs(env.ctx(), env.owner, env.keyDraft(account))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	wantRefusal(t, "revoke", env.store.RevokeServiceAccountKeyAs(env.ctx(), admin, writeOrgID, account, key.KeyID, now), storage.ErrOwnerOnly)
	wantRefusal(t, "disable", env.store.DisableServiceAccount(env.ctx(), writeOrgID, account, admin, now), storage.ErrOwnerOnly)
	wantRefusal(t, "enable", env.store.EnableServiceAccount(env.ctx(), writeOrgID, account, admin), storage.ErrOwnerOnly)
	wantRefusal(t, "delete", env.store.DeleteServiceAccountAs(env.ctx(), admin, writeOrgID, account), storage.ErrOwnerOnly)
	if err := env.store.RevokeServiceAccountKeyAs(env.ctx(), env.owner, writeOrgID, account, key.KeyID, now); err != nil {
		t.Fatalf("an Owner revokes: %v", err)
	}
	if err := env.store.DeleteServiceAccountAs(env.ctx(), env.owner, writeOrgID, account); err != nil {
		t.Fatalf("an Owner deletes: %v", err)
	}
}

func TestActingOnAServiceAccountNeedsTheActionAsHeldNow(t *testing.T) {
	env := newIAMEnv(t)
	developer := env.member("u-dev", "developer")
	account := env.account("deployer")
	_, err := env.store.CreateServiceAccountKeyAs(env.ctx(), developer, env.keyDraft(account))
	wantRefusal(t, "developer making a key", err, storage.ErrActorNotAllowed)
	wantRefusal(t, "developer deleting", env.store.DeleteServiceAccountAs(env.ctx(), developer, writeOrgID, account), storage.ErrActorNotAllowed)
	_, err = env.store.CreateServiceAccountKeyAs(env.ctx(), env.owner, env.keyDraft("sa-ghost"))
	wantRefusal(t, "key for an unknown account", err, storage.ErrServiceAccountNotFound)
}

// A key acts as the account for as long as it lives, so what the account gains later is judged by who made its keys:
// an Owner attaching a policy the key's maker does not hold is refused until that key is revoked.
func TestAttachIsRefusedBeyondTheMakerOfALiveKey(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	key, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(account))
	if err != nil {
		t.Fatal(err)
	}
	beyond := env.ownerPolicy("beyond", selfOnlyDocument)
	wantRefusal(t, "beyond the key's maker", env.attachAccount(account, customOf(beyond), iam.ScopeAll), storage.ErrBeyondActor)
	wantRefusal(t, "owner level for an Admin's key", env.attachAccount(account, managedOf(ownerPolicy), iam.ScopeAll), storage.ErrOwnerOnly)
	env.mustAttachAccount(account, customOf(env.ownerPolicy("reads", appGetDocument)), iam.ScopeAll)
	if err := env.store.RevokeServiceAccountKeyAs(env.ctx(), env.owner, writeOrgID, account, key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	env.mustAttachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
}

func TestAttachIgnoresAnExpiredKeyAndAnOwnersKey(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	if _, err := env.store.CreateServiceAccountKeyAs(env.ctx(), env.owner, env.keyDraft(account)); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(account)); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.db.Exec(`UPDATE service_account_keys SET expires_at = now() - interval '1 hour' WHERE created_by = $1`, admin); err != nil {
		t.Fatal(err)
	}
	env.mustAttachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
}

func TestAKeyRecordsWhoMadeIt(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	key, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(account))
	if err != nil || key.CreatedBy != admin {
		t.Fatalf("key = %+v, %v; want created by %s", key, err, admin)
	}
}

// An edit that widens a policy an account holds is judged by the makers of the account's live keys as an attach is.
func TestEditIsRefusedBeyondTheMakerOfALiveKey(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.admin("u-adm")
	account := env.account("deployer")
	shared := env.ownerPolicy("shared", appGetDocument)
	env.mustAttachAccount(account, customOf(shared), iam.ScopeAll)
	key, err := env.store.CreateServiceAccountKeyAs(env.ctx(), admin, env.keyDraft(account))
	if err != nil {
		t.Fatal(err)
	}
	edit := func() error {
		_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: env.owner, PolicyID: shared}, []byte(selfOnlyDocument))
		return err
	}
	wantRefusal(t, "widening a policy held by a key's account", edit(), storage.ErrBeyondActor)
	if err := env.store.RevokeServiceAccountKeyAs(env.ctx(), env.owner, writeOrgID, account, key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := edit(); err != nil {
		t.Fatalf("edit after the key is revoked: %v", err)
	}
}
