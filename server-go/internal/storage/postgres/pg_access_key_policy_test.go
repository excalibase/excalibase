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

// policyKey stores an active access key of user narrowed by policyID of the test org.
func (e *iamEnv) policyKey(user, policyID string) *domain.AccessToken {
	e.t.Helper()
	key := newKeyRow(e.t, user, time.Now().Add(24*time.Hour))
	key.PolicyRef, key.PolicyOrgID = policyID, writeOrgID
	if err := e.store.CreateToken(e.ctx(), key); err != nil {
		e.t.Fatalf("store a key with policy %s: %v", policyID, err)
	}
	return key
}

func (e *iamEnv) fullKey(user string) *domain.AccessToken {
	e.t.Helper()
	key := newKeyRow(e.t, user, time.Now().Add(24*time.Hour))
	if err := e.store.CreateToken(e.ctx(), key); err != nil {
		e.t.Fatal(err)
	}
	return key
}

// keyState is "active", "revoked" or "gone".
func (e *iamEnv) keyState(key *domain.AccessToken) string {
	e.t.Helper()
	stored, err := e.store.FindByAccessKeyID(e.ctx(), key.KeyID)
	if err != nil {
		e.t.Fatal(err)
	}
	switch {
	case stored == nil:
		return "gone"
	case stored.IsRevoked():
		return "revoked"
	}
	return "active"
}

func TestDeletingAKeyPolicyNeverWidensTheKey(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	key := env.policyKey(dev, policyID)

	err := env.store.DeletePolicy(env.ctx(), env.policyChange(policyID))
	var inUse *storage.PolicyKeysError
	if !errors.Is(err, storage.ErrPolicyUsedByKeys) || !errors.As(err, &inUse) {
		t.Fatalf("deleting a policy an active key uses: %v, want ErrPolicyUsedByKeys", err)
	}
	if len(inUse.KeyIDs) != 1 || inUse.KeyIDs[0] != key.KeyID {
		t.Fatalf("the refusal names keys %v, want [%s]", inUse.KeyIDs, key.KeyID)
	}

	if _, err := env.store.db.Exec(`UPDATE access_tokens SET policy_ref = NULL, policy_org_id = NULL WHERE key_id = $1`, key.KeyID); err == nil {
		t.Fatal("a key's policy was cleared, which would make it its owner's full credential")
	}
	if _, err := env.store.db.Exec(`DELETE FROM iam_policies WHERE id = $1`, policyID); err != nil {
		t.Fatalf("delete the policy underneath the API: %v", err)
	}
	if state := env.keyState(key); state != "gone" {
		t.Fatalf("the key outlived its policy (%s): with no policy it would be a full key", state)
	}
}

func TestDeletingAKeyPolicyAfterItsKeysAreRevokedRemovesThem(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	key := env.policyKey(dev, policyID)
	if err := env.store.RevokeAccessKey(env.ctx(), key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := env.store.DeletePolicy(env.ctx(), env.policyChange(policyID)); err != nil {
		t.Fatalf("a policy only revoked keys use: %v", err)
	}
	if state := env.keyState(key); state != "gone" {
		t.Fatalf("the revoked key is %s after its policy went", state)
	}
}

func TestLeavingAnOrgRevokesItsPolicyKeys(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	narrowed, full := env.policyKey(dev, policyID), env.fullKey(dev)

	if err := env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, dev)); err != nil {
		t.Fatalf("remove the member: %v", err)
	}
	if state := env.keyState(narrowed); state != "revoked" {
		t.Fatalf("the key of the org the person left is %s, want revoked", state)
	}
	if state := env.keyState(full); state != "active" {
		t.Fatalf("a key with no policy of that org is %s, want active", state)
	}
}

func TestMovingAMemberToAttachmentsOnlyKeepsTheirPolicyKeys(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	key := env.policyKey(dev, env.policy("deploy-only", false))
	env.mustAttach(dev, customOf(env.policy("with-deny", true)), iam.ScopeAll)
	if role := env.rowRole(dev); role != "" {
		t.Fatalf("a deny should move the person to attachments only; row role %q", role)
	}
	if state := env.keyState(key); state != "active" {
		t.Fatalf("a person who is still a member lost their key: %s", state)
	}
}

func TestRemovingAnAttachmentsOnlyPersonRevokesThePolicyKeys(t *testing.T) {
	env := newIAMEnv(t)
	person := env.rowTwoPerson("u-custom")
	key := env.policyKey(person, env.policy("deploy-only", false))
	env.mustDetach(person, customOf(attachedPolicyOf(t, env, person)), iam.ScopeAll)
	if state := env.keyState(key); state != "active" {
		t.Fatalf("a person who still holds an attachment lost their key: %s", state)
	}
	if err := env.store.RemovePrincipal(env.ctx(), env.change(env.owner, person)); err != nil {
		t.Fatalf("remove the person: %v", err)
	}
	if state := env.keyState(key); state != "revoked" {
		t.Fatalf("a person with nothing left in the org kept a key of it: %s", state)
	}
}

// attachedPolicyOf is the id of the one custom policy attached to the person.
func attachedPolicyOf(t *testing.T, env *iamEnv, person string) string {
	t.Helper()
	var policyID string
	err := env.store.db.QueryRow(`SELECT custom_policy_id FROM iam_attachments WHERE org_id = $1 AND user_id = $2 AND custom_policy_id IS NOT NULL`,
		writeOrgID, person).Scan(&policyID)
	if err != nil {
		t.Fatal(err)
	}
	return policyID
}

func TestManagedPolicyCannotBeAKeyPolicy(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	key := newKeyRow(t, dev, time.Now().Add(time.Hour))
	key.PolicyRef, key.PolicyOrgID = adminPolicy, writeOrgID
	if err := env.store.CreateToken(env.ctx(), key); !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("a key with managed policy %s: %v, want ErrPolicyNotFound", adminPolicy, err)
	}
	if _, err := env.store.KeyPolicyOrg(env.ctx(), adminPolicy, dev); !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("a managed policy resolved as a key policy: %v", err)
	}
}

func TestKeyPolicyOrgIsOnlyForMembersOfThatOrg(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	stranger := env.outsider("stranger-1")
	policyID := env.policy("deploy-only", false)
	if orgID, err := env.store.KeyPolicyOrg(env.ctx(), policyID, dev); err != nil || orgID != writeOrgID {
		t.Fatalf("a member's key policy: %q, %v", orgID, err)
	}
	if _, err := env.store.KeyPolicyOrg(env.ctx(), policyID, stranger); !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("an outsider resolved another org's policy: %v, want ErrPolicyNotFound", err)
	}
}

func TestKeyPolicyReadsTheCurrentVersion(t *testing.T) {
	env := newIAMEnv(t)
	policyID := env.policy("deploy-only", true)
	attachment, err := env.store.KeyPolicy(env.ctx(), writeOrgID, policyID)
	if err != nil {
		t.Fatal(err)
	}
	if attachment.CustomID != policyID || attachment.Version != 1 || !attachment.DenyBearing || attachment.Scope != iam.ScopeAll {
		t.Fatalf("key policy attachment = %+v", attachment)
	}
	if _, err := env.store.KeyPolicy(env.ctx(), "org-other", policyID); !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("a policy read for another org: %v", err)
	}
}

func TestPolicyKeyRoundTripsItsPolicy(t *testing.T) {
	env := newIAMEnv(t)
	dev := env.member("dev-1", domain.OrgRoleDeveloper)
	policyID := env.policy("deploy-only", false)
	key := env.policyKey(dev, policyID)
	stored, err := env.store.FindByAccessKeyID(env.ctx(), key.KeyID)
	if err != nil || stored == nil {
		t.Fatalf("find: %v", err)
	}
	if stored.PolicyRef != policyID || stored.PolicyOrgID != writeOrgID {
		t.Fatalf("stored policy %q in %q", stored.PolicyRef, stored.PolicyOrgID)
	}
}
