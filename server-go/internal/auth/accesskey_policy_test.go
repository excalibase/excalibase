package auth

import (
	"context"
	"testing"
)

// A key's secret is bound to whether it carries a policy, so a row that loses its policy (a direct write, or a
// binary that does not know key policies) no longer authenticates as anyone's full key.
func TestPolicyKeySecretVerifiesOnlyWithItsPolicy(t *testing.T) {
	lookup, key := newKeyFixture(t)
	row := lookup.keys[key.KeyID]
	row.PolicyRef, row.PolicyOrgID = "pol-1", "org-1"
	row.SecretHash = HashPolicyKeySecret(key.Secret)
	if HashPolicyKeySecret(key.Secret) == HashAccessKeySecret(key.Secret) {
		t.Fatal("a policy key's digest is the same as a full key's")
	}
	if VerifyAccessKeySecret(key.Secret, row.SecretHash) {
		t.Fatal("a policy key's digest verifies as a full key's: a binary without key policies would accept it")
	}

	got, _, err := resolveAccessKey(context.Background(), lookup, key.Raw)
	if err != nil || got == nil {
		t.Fatalf("the policy key did not resolve: %v", err)
	}

	row.PolicyRef, row.PolicyOrgID = "", ""
	if got, _, _ := resolveAccessKey(context.Background(), lookup, key.Raw); got != nil {
		t.Fatal("a key whose policy was cleared still authenticates, now as a full key")
	}

	row.PolicyRef, row.PolicyOrgID = "pol-1", "org-1"
	row.SecretHash = HashAccessKeySecret(key.Secret)
	if got, _, _ := resolveAccessKey(context.Background(), lookup, key.Raw); got != nil {
		t.Fatal("a key with a policy and a full key's digest authenticates")
	}
}
