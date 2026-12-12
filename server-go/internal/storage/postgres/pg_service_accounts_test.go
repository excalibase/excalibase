//go:build integration

package postgres

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const noAddr = "203.0.113.0/24"

func seedServiceAccount(t *testing.T, store *Store, orgID, name string) string {
	t.Helper()
	account, err := store.CreateServiceAccount(credgen.Unchecked(context.Background()), storage.ServiceAccountDraft{OrgID: orgID, Name: name})
	if err != nil {
		t.Fatalf("create service account %s: %v", name, err)
	}
	return account.ID
}

// ownerOfAccount is the owner of the account's org, who makes the keys these tests store.
func ownerOfAccount(t *testing.T, store *Store, accountID string) string {
	t.Helper()
	var owner string
	err := store.db.QueryRow(`SELECT o.owner_id FROM service_accounts a JOIN orgs o ON o.id = a.org_id WHERE a.id = $1`, accountID).Scan(&owner)
	if err != nil {
		t.Fatal(err)
	}
	return owner
}

// seedKey stores a key for the account and returns what a caller would present.
func seedKey(t *testing.T, store *Store, orgID, accountID string, expires time.Time) (auth.ServiceAccountKey, error) {
	t.Helper()
	key, err := auth.GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateServiceAccountKey(credgen.Unchecked(context.Background()), storage.ServiceAccountKeyDraft{
		OrgID: orgID, ServiceAccountID: accountID, KeyID: key.KeyID, CreatedBy: ownerOfAccount(t, store, accountID),
		SecretHash: auth.HashAccessKeySecret(key.Secret), ExpiresAt: expires,
	})
	return key, err
}

func inOneHour() time.Time { return time.Now().Add(time.Hour) }

func TestServiceAccountCreateListDisableDelete(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-sa", owner)
	seedOrgWithOwner(t, store, "org-other", owner)

	idB := seedServiceAccount(t, store, "org-sa", "beta-deploy")
	seedServiceAccount(t, store, "org-sa", "alpha-deploy")
	seedServiceAccount(t, store, "org-other", "alpha-deploy")

	if _, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: "org-sa", Name: "alpha-deploy"}); !errors.Is(err, storage.ErrServiceAccountNameTaken) {
		t.Fatalf("duplicate name in one org: %v", err)
	}
	if _, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: "org-sa", Name: "Bad Name"}); !errors.Is(err, storage.ErrServiceAccountName) {
		t.Fatalf("bad name: %v", err)
	}
	if _, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: "org-missing", Name: "ghost"}); !errors.Is(err, storage.ErrOrgNotFound) {
		t.Fatalf("missing org: %v", err)
	}
	listed, err := store.ListServiceAccounts(ctx, "org-sa")
	if err != nil || len(listed) != 2 || listed[0].Name != "alpha-deploy" || listed[1].Name != "beta-deploy" {
		t.Fatalf("list = %+v, %v", listed, err)
	}

	if err := store.DisableServiceAccount(ctx, "org-other", idB, owner, time.Now()); !errors.Is(err, storage.ErrServiceAccountNotFound) {
		t.Fatalf("disable through another org: %v", err)
	}
	if err := store.DisableServiceAccount(ctx, "org-sa", idB, owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if listed, _ = store.ListServiceAccounts(ctx, "org-sa"); listed[1].DisabledAt == nil {
		t.Fatal("the account is not marked disabled")
	}
	if err := store.DeleteServiceAccount(ctx, "org-other", idB); !errors.Is(err, storage.ErrServiceAccountNotFound) {
		t.Fatalf("delete through another org: %v", err)
	}
	if err := store.DeleteServiceAccount(ctx, "org-sa", idB); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteServiceAccount(ctx, "org-sa", idB); !errors.Is(err, storage.ErrServiceAccountNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

func TestServiceAccountKeyLifecycle(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-k", owner)
	seedOrgWithOwner(t, store, "org-k2", owner)
	accountID := seedServiceAccount(t, store, "org-k", "ci")

	first, err := seedKey(t, store, "org-k", accountID, inOneHour())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seedKey(t, store, "org-k2", accountID, inOneHour()); !errors.Is(err, storage.ErrServiceAccountNotFound) {
		t.Fatalf("a key through another org: %v", err)
	}
	if _, err := seedKey(t, store, "org-k", accountID, time.Now().Add(-time.Minute)); !errors.Is(err, storage.ErrServiceAccountKeyShape) {
		t.Fatalf("a key that is already expired: %v", err)
	}
	if _, err := store.CreateServiceAccountKey(ctx, storage.ServiceAccountKeyDraft{OrgID: "org-k", ServiceAccountID: accountID,
		CreatedBy: ownerOfAccount(t, store, accountID), KeyID: auth.AccessKeyPrefix + "AAAAAAAAAAAAAAAA", SecretHash: "x", ExpiresAt: inOneHour()}); !errors.Is(err, storage.ErrServiceAccountKeyShape) {
		t.Fatalf("an access key id in the service account table: %v", err)
	}

	found, err := store.FindServiceAccountKeyByID(ctx, first.KeyID)
	if err != nil || found == nil || found.OrgID != "org-k" || found.ServiceAccountID != accountID || found.SecretHash != auth.HashAccessKeySecret(first.Secret) {
		t.Fatalf("find = %+v, %v", found, err)
	}
	if missing, err := store.FindServiceAccountKeyByID(ctx, "EXSKAAAAAAAAAAAAAAAA"); missing != nil || err != nil {
		t.Fatalf("unknown id = %+v, %v", missing, err)
	}
	if err := store.RevokeServiceAccountKey(ctx, "org-k2", accountID, first.KeyID, time.Now()); !errors.Is(err, storage.ErrServiceAccountKeyGone) {
		t.Fatalf("revoke through another org: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := store.RevokeServiceAccountKey(ctx, "org-k", accountID, first.KeyID, time.Now()); err != nil {
			t.Fatalf("revoke %d: %v", i, err)
		}
	}
	keys, err := store.ListServiceAccountKeys(ctx, "org-k", accountID)
	if err != nil || len(keys) != 1 || !keys[0].IsRevoked() || keys[0].RevokedAt == nil {
		t.Fatalf("list = %+v, %v", keys, err)
	}
	if err := store.TouchServiceAccountKeyLastUsed(ctx, first.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestServiceAccountKeySlotsFreeWhenRevokedOrDisabled(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-slots", owner)
	accountID := seedServiceAccount(t, store, "org-slots", "ci")

	first, _ := seedKey(t, store, "org-slots", accountID, inOneHour())
	if _, err := seedKey(t, store, "org-slots", accountID, inOneHour()); err != nil {
		t.Fatal(err)
	}
	if _, err := seedKey(t, store, "org-slots", accountID, inOneHour()); !errors.Is(err, storage.ErrServiceAccountKeyLimit) {
		t.Fatalf("third active key: %v", err)
	}
	if err := store.RevokeServiceAccountKey(ctx, "org-slots", accountID, first.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := seedKey(t, store, "org-slots", accountID, inOneHour()); err != nil {
		t.Fatalf("a revoked key must free its slot: %v", err)
	}
	if err := store.DisableServiceAccount(ctx, "org-slots", accountID, owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := seedKey(t, store, "org-slots", accountID, inOneHour()); !errors.Is(err, storage.ErrServiceAccountDisabled) {
		t.Fatalf("a key for a disabled account: %v", err)
	}
}

func TestServiceAccountCapsPerAccountAndPerOrg(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-caps", owner)

	var created, refused atomic.Int32
	var wg sync.WaitGroup
	names := make([]string, storage.MaxServiceAccountsPerOrg+15)
	for i := range names {
		names[i] = "acct-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	for _, name := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: "org-caps", Name: name})
			switch {
			case err == nil:
				created.Add(1)
			case errors.Is(err, storage.ErrServiceAccountLimit):
				refused.Add(1)
			default:
				t.Errorf("create %s: %v", name, err)
			}
		}()
	}
	wg.Wait()
	if int(created.Load()) != storage.MaxServiceAccountsPerOrg || int(refused.Load()) != len(names)-storage.MaxServiceAccountsPerOrg {
		t.Fatalf("created %d, refused %d of %d concurrent creates", created.Load(), refused.Load(), len(names))
	}
	if held := countRows(t, store, "service_accounts"); held != storage.MaxServiceAccountsPerOrg {
		t.Fatalf("%d accounts stored", held)
	}

	accountID := seedAccountIn(t, store, "org-caps")
	created.Store(0)
	refused.Store(0)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := seedKey(t, store, "org-caps", accountID, inOneHour())
			switch {
			case err == nil:
				created.Add(1)
			case errors.Is(err, storage.ErrServiceAccountKeyLimit):
				refused.Add(1)
			default:
				t.Errorf("create key: %v", err)
			}
		}()
	}
	wg.Wait()
	if int(created.Load()) != storage.MaxActiveKeysPerServiceAccount || refused.Load() != 12-int32(storage.MaxActiveKeysPerServiceAccount) {
		t.Fatalf("created %d keys, refused %d of 12 concurrent creates", created.Load(), refused.Load())
	}
}

// seedAccountIn frees one slot of a full org by deleting an account, then makes a new one.
func seedAccountIn(t *testing.T, store *Store, orgID string) string {
	t.Helper()
	accounts, err := store.ListServiceAccounts(credgen.Unchecked(context.Background()), orgID)
	if err != nil || len(accounts) == 0 {
		t.Fatalf("list: %v", err)
	}
	if err := store.DeleteServiceAccount(credgen.Unchecked(context.Background()), orgID, accounts[0].ID); err != nil {
		t.Fatal(err)
	}
	return seedServiceAccount(t, store, orgID, "keyed")
}

func TestOrgDeleteRemovesServiceAccountsAndKeys(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-gone", owner)
	seedOrgWithOwner(t, store, "org-stays", owner)
	goneID := seedServiceAccount(t, store, "org-gone", "ci")
	staysID := seedServiceAccount(t, store, "org-stays", "ci")
	if _, err := seedKey(t, store, "org-gone", goneID, inOneHour()); err != nil {
		t.Fatal(err)
	}
	stays, err := seedKey(t, store, "org-stays", staysID, inOneHour())
	if err != nil {
		t.Fatal(err)
	}

	if err := store.DeleteOrg(ctx, "org-gone"); err != nil {
		t.Fatal(err)
	}
	if accounts, keys := countRows(t, store, "service_accounts"), countRows(t, store, "service_account_keys"); accounts != 1 || keys != 1 {
		t.Fatalf("after the org delete %d accounts and %d keys remain, want 1 and 1", accounts, keys)
	}
	if found, _ := store.FindServiceAccountKeyByID(ctx, stays.KeyID); found == nil {
		t.Fatal("another org's key was removed")
	}
}

func TestDeletingTheCreatorKeepsTheAccountAndItsKeys(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-creator", owner)
	addInvitee(t, store, "u-creator")
	account, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: "org-creator", Name: "ci", CreatedBy: "u-creator"})
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, `DELETE FROM users WHERE id = $1`, "u-creator")
	accounts, err := store.ListServiceAccounts(ctx, "org-creator")
	if err != nil || len(accounts) != 1 || accounts[0].ID != account.ID || accounts[0].CreatedBy != "" {
		t.Fatalf("after the creator is deleted: %+v, %v", accounts, err)
	}
}

func TestSuspendedOrgDisablesItsServiceAccounts(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-susp", owner)
	accountID := seedServiceAccount(t, store, "org-susp", "ci")
	key, err := seedKey(t, store, "org-susp", accountID, inOneHour())
	if err != nil {
		t.Fatal(err)
	}
	verify := func() error {
		_, err := auth.VerifyServiceAccountKey(ctx, store, nil, noAddr, key.Raw, time.Now())
		return err
	}
	if err := verify(); err != nil {
		t.Fatalf("before the suspension: %v", err)
	}

	console := NewAdminConsole(store.DB())
	if err := console.Suspend(ctx, adminconsole.Suspension{UserID: owner, Reason: "abuse", At: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	if err := verify(); !errors.Is(err, auth.ErrServiceAccountInactive) {
		t.Fatalf("a suspended org's key authenticated: %v", err)
	}
	if err := console.Unsuspend(ctx, owner); err != nil {
		t.Fatal(err)
	}
	if err := verify(); err != nil {
		t.Fatalf("after the unsuspend: %v", err)
	}

	mustExec(t, store, `INSERT INTO abuse_suspensions (user_id, reason, suspended_at) VALUES ($1, 'x', now())`, owner)
	if err := verify(); !errors.Is(err, auth.ErrServiceAccountInactive) {
		t.Fatalf("a suspension row alone must refuse the key: %v", err)
	}
	mustExec(t, store, `DELETE FROM abuse_suspensions WHERE user_id = $1`, owner)
	mustExec(t, store, `UPDATE users SET active = FALSE WHERE id = $1`, owner)
	if err := verify(); !errors.Is(err, auth.ErrServiceAccountInactive) {
		t.Fatalf("an inactive owner must refuse the key: %v", err)
	}
}

// A key made by a member who is not the org owner stops when that member is suspended or inactive, as one
// of a suspended owner does, and works again when they are reactivated; nothing is revoked. The owner's own
// keys are untouched meanwhile, and the listing says why the key is refused.
func TestSuspendedMakerStopsTheirKeysUntilReactivated(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-maker", owner)
	addInvitee(t, store, "u-maker")
	accountID := seedServiceAccount(t, store, "org-maker", "ci")
	makerKey := seedKeyBy(t, store, "org-maker", accountID, "u-maker")
	ownerKey, err := seedKey(t, store, "org-maker", accountID, inOneHour())
	if err != nil {
		t.Fatal(err)
	}
	verify := func(raw string) error {
		_, err := auth.VerifyServiceAccountKey(ctx, store, nil, noAddr, raw, time.Now())
		return err
	}
	if err := verify(makerKey.Raw); err != nil {
		t.Fatalf("before the suspension: %v", err)
	}
	for name, suspend := range map[string][2]string{
		"suspension row": {`INSERT INTO abuse_suspensions (user_id, reason, suspended_at) VALUES ('u-maker', 'x', now())`, `DELETE FROM abuse_suspensions WHERE user_id = 'u-maker'`},
		"inactive":       {`UPDATE users SET active = FALSE WHERE id = 'u-maker'`, `UPDATE users SET active = TRUE WHERE id = 'u-maker'`},
	} {
		mustExec(t, store, suspend[0])
		if err := verify(makerKey.Raw); !errors.Is(err, auth.ErrServiceAccountInactive) {
			t.Fatalf("%s: a suspended maker's key authenticated: %v", name, err)
		}
		if err := verify(ownerKey.Raw); err != nil {
			t.Fatalf("%s: the owner's key must be unaffected: %v", name, err)
		}
		requireOnlyMakerFlagged(t, store, accountID, makerKey.KeyID, name)
		mustExec(t, store, suspend[1])
		if err := verify(makerKey.Raw); err != nil {
			t.Fatalf("%s: after the maker is reactivated: %v", name, err)
		}
	}
}

// requireOnlyMakerFlagged checks the listing: every key is still active, and only the suspended maker's carries the flag.
func requireOnlyMakerFlagged(t *testing.T, store *Store, accountID, flaggedKeyID, step string) {
	t.Helper()
	keys, err := store.ListServiceAccountKeys(credgen.Unchecked(context.Background()), "org-maker", accountID)
	if err != nil || len(keys) != 2 {
		t.Fatalf("%s: list = %+v, %v", step, keys, err)
	}
	for _, k := range keys {
		if want := k.KeyID == flaggedKeyID; k.MakerSuspended != want || k.Status != "active" {
			t.Fatalf("%s: key %s makerSuspended=%v status=%s, want makerSuspended=%v and still active", step, k.KeyID, k.MakerSuspended, k.Status, want)
		}
	}
}

func seedKeyBy(t *testing.T, store *Store, orgID, accountID, maker string) auth.ServiceAccountKey {
	t.Helper()
	key, err := auth.GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.CreateServiceAccountKey(credgen.Unchecked(context.Background()), storage.ServiceAccountKeyDraft{
		OrgID: orgID, ServiceAccountID: accountID, KeyID: key.KeyID, CreatedBy: maker,
		SecretHash: auth.HashAccessKeySecret(key.Secret), ExpiresAt: inOneHour(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestDisabledServiceAccountKeyIsRefused(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := credgen.Unchecked(context.Background())
	seedOrgWithOwner(t, store, "org-dis", owner)
	accountID := seedServiceAccount(t, store, "org-dis", "ci")
	key, _ := seedKey(t, store, "org-dis", accountID, inOneHour())
	if err := store.DisableServiceAccount(ctx, "org-dis", accountID, owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := auth.VerifyServiceAccountKey(ctx, store, nil, noAddr, key.Raw, time.Now()); !errors.Is(err, auth.ErrServiceAccountInactive) {
		t.Fatalf("a disabled account's key: %v", err)
	}
}

func TestServiceAccountMigrationUpDownUp(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-mig", owner)
	seedServiceAccount(t, store, "org-mig", "ci")
	if err := store.migrateTo(serviceAccountMigration - 1); err != nil {
		t.Fatalf("down: %v", err)
	}
	var tables int
	if err := store.db.QueryRow(`SELECT count(*) FROM pg_class WHERE relname IN ('service_accounts', 'service_account_keys')`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("after down: %d tables, %v", tables, err)
	}
	if err := store.DeleteOrg(credgen.Unchecked(context.Background()), "org-mig"); err != nil {
		t.Fatalf("an org delete on the previous schema: %v", err)
	}
	if err := store.migrateTo(serviceAccountMigration); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

const serviceAccountMigration = 179
