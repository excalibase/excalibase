//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// freshPolicyKey is an unsaved key of user with policyID of the test org.
func freshPolicyKey(t *testing.T, user, policyID string) *domain.AccessToken {
	t.Helper()
	key := newKeyRow(t, user, time.Now().Add(24*time.Hour))
	key.PolicyRef, key.PolicyOrgID = policyID, writeOrgID
	return key
}

// activePolicyKeysOf counts the active keys of user that carry a policy of the test org.
func (e *iamEnv) activePolicyKeysOf(user string) int {
	e.t.Helper()
	var active int
	err := e.store.db.QueryRow(`SELECT count(*) FROM access_tokens WHERE user_id = $1 AND policy_org_id = $2 AND status = 'active'`,
		user, writeOrgID).Scan(&active)
	if err != nil {
		e.t.Fatal(err)
	}
	return active
}

// leaveWithoutTheRevoke removes the person from the org with the triggers off, as if the leave had committed
// between the mint's membership check and its insert, so the key the mint then writes is the only thing left.
func (e *iamEnv) leaveWithoutTheRevoke(user string) {
	e.t.Helper()
	tx, err := e.store.db.Begin()
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`DELETE FROM iam_attachments WHERE org_id = $1 AND user_id = $2`,
		`DELETE FROM org_members WHERE org_id = $1 AND user_id = $2`,
	} {
		args := []any{writeOrgID, user}
		if statement[0] == 'S' {
			args = nil
		}
		if _, err := tx.Exec(statement, args...); err != nil {
			e.t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(); err != nil {
		e.t.Fatal(err)
	}
}

func TestAKeyPolicyMintedAfterItsOwnerLeftIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	if err := env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, dev)); err != nil {
		t.Fatal(err)
	}
	err := env.store.CreateAccessKeyCapped(env.ctx(), freshPolicyKey(t, dev, policyID), domain.MaxActiveAccessKeys)
	if !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("a key minted with the policy of an org its owner left: %v, want ErrPolicyNotFound", err)
	}
	if active := env.activePolicyKeysOf(dev); active != 0 {
		t.Fatalf("%d active keys of an org their owner left", active)
	}
}

func TestAPolicyKeyRotatedAfterItsOwnerLeftIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	old := env.policyKey(dev, policyID)
	env.leaveWithoutTheRevoke(dev)
	_, err := env.store.RotateAccessKey(env.ctx(), old.KeyID, freshPolicyKey(t, dev, policyID), 0, domain.MaxActiveAccessKeys)
	if !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("a rotation into the policy of an org its owner left: %v, want ErrPolicyNotFound", err)
	}
	if state := env.keyState(old); state != "active" {
		t.Fatalf("the refused rotation still retired the old key: %s", state)
	}
}

// Each round races a mint, or a rotation, against the person leaving the org. Whichever wins, no key of that org
// may be active once both are done.
func TestAKeyMintOrRotationRacingALeaveNeverLeavesAnActiveKey(t *testing.T) {
	env := newIAMEnv(t)
	policyID := env.policy("deploy-only", false)
	for round := 0; round < 24; round++ {
		dev := env.member(fmt.Sprintf("dev-race-%d", round), domain.OrgRoleDeveloper)
		write := func() error {
			return env.store.CreateAccessKeyCapped(env.ctx(), freshPolicyKey(t, dev, policyID), domain.MaxActiveAccessKeys)
		}
		if round%2 == 1 {
			old := env.policyKey(dev, policyID)
			write = func() error {
				_, err := env.store.RotateAccessKey(env.ctx(), old.KeyID, freshPolicyKey(t, dev, policyID), time.Hour, domain.MaxActiveAccessKeys)
				return err
			}
		}
		var wg sync.WaitGroup
		start := make(chan struct{})
		var leaveErr, writeErr error
		wg.Add(2)
		go func() { defer wg.Done(); <-start; writeErr = write() }()
		go func() {
			defer wg.Done()
			<-start
			leaveErr = env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, dev))
		}()
		close(start)
		wg.Wait()
		if leaveErr != nil {
			t.Fatalf("round %d: the leave: %v", round, leaveErr)
		}
		if writeErr != nil && !errors.Is(writeErr, storage.ErrPolicyNotFound) && !errors.Is(writeErr, storage.ErrAccessKeyNotRotatable) {
			t.Fatalf("round %d: the key write failed for another reason than the leave: %v", round, writeErr)
		}
		if active := env.activePolicyKeysOf(dev); active != 0 {
			t.Fatalf("round %d: %d active keys of the org after their owner left", round, active)
		}
	}
}

// oldBinaryRotate is the rotation of a binary before 000188: it retires the old key, then inserts the new one
// without policy_org_id and without the policy, in one transaction.
func (e *iamEnv) oldBinaryRotate(old *domain.AccessToken, retire string) error {
	e.t.Helper()
	fresh := newKeyRow(e.t, old.UserID, time.Now().Add(24*time.Hour))
	tx, err := e.store.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(retire, old.KeyID); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO access_tokens (token_hash, token_prefix, user_id, name, created_at, expires_at, scopes, project_id, permissions, key_id, secret_hash, hash_alg, policy_ref)
		VALUES ($1,$2,$3,$4,now(),$5,NULL,NULL,NULL,$6,$7,'sha256-v1',NULL)`,
		fresh.TokenHash, fresh.TokenPrefix, fresh.UserID, fresh.Name, fresh.ExpiresAt, fresh.KeyID, fresh.SecretHash)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func TestAnOldBinaryCannotRotateAPolicyKeyIntoAFullOne(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	for name, retire := range map[string]string{
		"at once":     `UPDATE access_tokens SET status = 'revoked', revoked_at = now() WHERE key_id = $1`,
		"after grace": `UPDATE access_tokens SET expires_at = now() + interval '1 hour' WHERE key_id = $1`,
	} {
		old := env.policyKey(dev, policyID)
		if err := env.oldBinaryRotate(old, retire); err == nil {
			t.Fatalf("%s: an old binary rotated a policy key into a key with no policy", name)
		}
		if state := env.keyState(old); state != "active" {
			t.Fatalf("%s: the failed rotation left the old key %s", name, state)
		}
	}
	var full int
	if err := env.store.db.QueryRow(`SELECT count(*) FROM access_tokens WHERE user_id = $1 AND policy_ref IS NULL`, dev).Scan(&full); err != nil || full != 0 {
		t.Fatalf("%d keys with no policy (%v)", full, err)
	}
}

func TestPlainAndPolicyKeysStillRotateAndRevoke(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	plain, narrowed := env.fullKey(dev), env.policyKey(dev, policyID)
	if err := env.oldBinaryRotate(plain, `UPDATE access_tokens SET status = 'revoked', revoked_at = now() WHERE key_id = $1`); err != nil {
		t.Fatalf("an old binary rotating a key with no policy: %v", err)
	}
	if _, err := env.store.RotateAccessKey(env.ctx(), narrowed.KeyID, freshPolicyKey(t, dev, policyID), time.Hour, domain.MaxActiveAccessKeys); err != nil {
		t.Fatalf("this binary rotating a policy key: %v", err)
	}
	if err := env.store.RevokeAccessKey(env.ctx(), narrowed.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := env.store.CreateToken(env.ctx(), newKeyRow(t, dev, time.Now().Add(time.Hour))); err != nil {
		t.Fatalf("a key with no policy after a policy key was revoked: %v", err)
	}
}
