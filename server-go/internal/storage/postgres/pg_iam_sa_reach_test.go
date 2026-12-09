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
