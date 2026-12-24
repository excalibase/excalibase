//go:build integration

package postgres

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func keyExpiring(t *testing.T, env *iamEnv, account string, expires time.Time) error {
	t.Helper()
	_, err := seedKey(t, env.store, writeOrgID, account, expires)
	return err
}

func TestServiceAccountKeyLifetimeIsCappedAtCreate(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	limit := storage.MaxServiceAccountKeyLifetime
	wantRefusal(t, "a key with no expiry", keyExpiring(t, env, account, time.Time{}), storage.ErrServiceAccountKeyShape)
	wantRefusal(t, "a key a minute over the cap", keyExpiring(t, env, account, time.Now().Add(limit+time.Minute)), storage.ErrServiceAccountKeyLifetime)
	wantRefusal(t, "a key years over the cap", keyExpiring(t, env, account, time.Now().Add(5*limit)), storage.ErrServiceAccountKeyLifetime)
	if err := keyExpiring(t, env, account, time.Now().Add(limit)); err != nil {
		t.Fatalf("a key exactly at the cap: %v", err)
	}
	keys, err := env.store.ListServiceAccountKeys(env.ctx(), writeOrgID, account)
	if err != nil || len(keys) != 1 {
		t.Fatalf("refused keys left rows: %d, %v", len(keys), err)
	}
}

// A rotation mints the new key and revokes the old one; the new key meets the same cap.
func TestServiceAccountKeyRotationMeetsTheCap(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	old, err := seedKey(t, env.store, writeOrgID, account, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "a rotated key over the cap", keyExpiring(t, env, account, time.Now().Add(storage.MaxServiceAccountKeyLifetime+time.Hour)), storage.ErrServiceAccountKeyLifetime)
	if err := keyExpiring(t, env, account, time.Now().Add(storage.MaxServiceAccountKeyLifetime)); err != nil {
		t.Fatalf("a rotated key at the cap: %v", err)
	}
	if err := env.store.RevokeServiceAccountKey(env.ctx(), writeOrgID, account, old.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func (e *iamEnv) disabledAccount(name string) string {
	e.t.Helper()
	account := e.account(name)
	if err := e.store.DisableServiceAccount(e.ctx(), writeOrgID, account, e.owner, time.Now()); err != nil {
		e.t.Fatal(err)
	}
	return account
}

func (e *iamEnv) isDisabled(account string) bool {
	e.t.Helper()
	var disabled bool
	if err := e.store.db.QueryRow(`SELECT disabled_at IS NOT NULL FROM service_accounts WHERE id = $1`, account).Scan(&disabled); err != nil {
		e.t.Fatal(err)
	}
	return disabled
}

func TestServiceAccountReEnableByAPermittedActor(t *testing.T) {
	env := newIAMEnv(t)
	for name, actor := range map[string]string{"owner": env.owner, "admin": env.member("u-adm", domain.OrgRoleAdmin)} {
		account := env.disabledAccount("bot-" + name)
		if err := env.store.EnableServiceAccount(env.ctx(), writeOrgID, account, actor); err != nil {
			t.Fatalf("enable by the %s: %v", name, err)
		}
		if env.isDisabled(account) {
			t.Fatalf("the %s's enable left the account disabled", name)
		}
		if err := env.store.EnableServiceAccount(env.ctx(), writeOrgID, account, actor); err != nil {
			t.Fatalf("enabling an enabled account: %v", err)
		}
	}
}

func TestServiceAccountReEnableAndDisableAreRefusedForOthers(t *testing.T) {
	env := newIAMEnv(t)
	disabled := env.disabledAccount("off")
	enabled := env.account("on")
	for name, actor := range map[string]string{
		"viewer": env.member("u-viewer", domain.OrgRoleViewer), "developer": env.member("u-dev", domain.OrgRoleDeveloper),
		"outsider": env.outsider("u-nobody"), "missing user": "u-missing", "nobody": "",
	} {
		wantRefusal(t, "enable by a "+name, env.store.EnableServiceAccount(env.ctx(), writeOrgID, disabled, actor), storage.ErrActorNotAllowed)
		wantRefusal(t, "disable by a "+name, env.store.DisableServiceAccount(env.ctx(), writeOrgID, enabled, actor, time.Now()), storage.ErrActorNotAllowed)
	}
	if !env.isDisabled(disabled) || env.isDisabled(enabled) {
		t.Fatal("a refused actor changed an account")
	}
}

func TestServiceAccountReEnableFindsOnlyItsOwnOrgsAccounts(t *testing.T) {
	env := newIAMEnv(t)
	seedOrgWithOwner(t, env.store, "org-other", env.owner)
	foreign := seedServiceAccount(t, env.store, "org-other", "foreign")
	if err := env.store.DisableServiceAccount(env.ctx(), "org-other", foreign, env.owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "enable through another org", env.store.EnableServiceAccount(env.ctx(), writeOrgID, foreign, env.owner), storage.ErrServiceAccountNotFound)
	wantRefusal(t, "enable of an account that is not there", env.store.EnableServiceAccount(env.ctx(), writeOrgID, "sa-none", env.owner), storage.ErrServiceAccountNotFound)
	wantRefusal(t, "enable in an org that is not there", env.store.EnableServiceAccount(env.ctx(), "org-none", foreign, env.owner), storage.ErrOrgNotFound)
}

// An Admin is demoted and the demotion commits while the Admin's enable waits: the actor is judged on the
// right held now, inside the transaction.
func TestServiceAccountReEnableByADemotedAdminIsRefusedInsideTheTransaction(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	account := env.disabledAccount("off")
	demotion := env.mustBegin()
	if _, err := demotion.Exec(`UPDATE org_members SET role = $1 WHERE org_id = $2 AND user_id = $3`, domain.OrgRoleViewer, writeOrgID, admin); err != nil {
		t.Fatal(err)
	}
	enable := goRun(func() error { return env.store.EnableServiceAccount(env.ctx(), writeOrgID, account, admin) })
	enable.settle(t, env.store)
	mustCommit(t, demotion)
	wantRefusal(t, "enable by the demoted admin", enable.result(), storage.ErrActorNotAllowed)
	if !env.isDisabled(account) {
		t.Fatal("the demoted admin's enable took effect")
	}
}

// A delete that commits while an enable waits leaves the enable nothing to change.
func TestServiceAccountReEnableAfterAConcurrentDeleteFindsNothing(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	account := env.disabledAccount("off")
	deletion := env.mustBegin()
	if _, err := deletion.Exec(`DELETE FROM service_accounts WHERE id = $1`, account); err != nil {
		t.Fatal(err)
	}
	enable := goRun(func() error { return env.store.EnableServiceAccount(env.ctx(), writeOrgID, account, env.owner) })
	enable.settle(t, env.store)
	mustCommit(t, deletion)
	wantRefusal(t, "enable after the delete", enable.result(), storage.ErrServiceAccountNotFound)
}

func TestServiceAccountReEnableRacingDeleteNeverFailsOddly(t *testing.T) {
	env := newIAMEnv(t)
	for round := range 20 {
		account := env.disabledAccount("race-" + time.Duration(round).String())
		var wg sync.WaitGroup
		var enableErr, deleteErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			enableErr = env.store.EnableServiceAccount(env.ctx(), writeOrgID, account, env.owner)
		}()
		go func() { defer wg.Done(); deleteErr = env.store.DeleteServiceAccount(env.ctx(), writeOrgID, account) }()
		wg.Wait()
		if deleteErr != nil || (enableErr != nil && !errors.Is(enableErr, storage.ErrServiceAccountNotFound)) {
			t.Fatalf("round %d: enable %v, delete %v", round, enableErr, deleteErr)
		}
		accounts, _ := env.store.ListServiceAccounts(env.ctx(), writeOrgID)
		for _, left := range accounts {
			if left.ID == account {
				t.Fatalf("round %d: the account survived its delete", round)
			}
		}
	}
}

// Verifying a key through the real store records when it was last used, off the request path, and a refused
// key is never recorded.
func TestServiceAccountKeyVerificationRecordsLastUsed(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	good, err := seedKey(t, env.store, writeOrgID, account, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := seedKey(t, env.store, writeOrgID, account, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.RevokeServiceAccountKey(env.ctx(), writeOrgID, account, revoked.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.VerifyServiceAccountKey(env.ctx(), env.store, nil, noAddr, revoked.Raw, time.Now()); err == nil {
		t.Fatal("a revoked key verified")
	}
	if _, err := auth.VerifyServiceAccountKey(env.ctx(), env.store, nil, noAddr, good.Raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	used := env.waitForKeyUse(account, good.KeyID)
	if used[revoked.KeyID] {
		t.Fatal("a refused key was recorded as used")
	}
}

// waitForKeyUse polls until the key has a last_used time and returns which of the account's keys have one.
func (e *iamEnv) waitForKeyUse(account, keyID string) map[string]bool {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		keys, err := e.store.ListServiceAccountKeys(e.ctx(), writeOrgID, account)
		if err != nil {
			e.t.Fatal(err)
		}
		used := map[string]bool{}
		for _, key := range keys {
			used[key.KeyID] = key.LastUsed != nil
		}
		if used[keyID] {
			return used
		}
		if time.Now().After(deadline) {
			e.t.Fatal("last_used was never written")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
