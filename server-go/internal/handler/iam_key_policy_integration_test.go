//go:build integration

package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestDeletingAKeyPolicyIs409WithTheKeyIDs(t *testing.T) {
	o := newIAMOrg(t)
	policy := o.createPolicy("deploy-only", iamAppGet, testAliceID)
	key, err := auth.GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := o.store.CreateToken(credgen.Unchecked(t.Context()), &domain.AccessToken{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, UserID: testDaveID, Name: "deploy",
		SecretHash: auth.HashPolicyKeySecret(key.Secret), ExpiresAt: &expires, PolicyRef: policy, PolicyOrgID: o.id,
	}); err != nil {
		t.Fatal(err)
	}
	refused := o.call("DELETE", iamPoliciesDir+policy, "", testAliceID)
	wantCode(t, "delete a policy an active key uses", refused, http.StatusConflict)
	var body struct {
		KeyIDs []string `json:"keyIds"`
	}
	if err := json.NewDecoder(refused.Body).Decode(&body); err != nil || len(body.KeyIDs) != 1 || body.KeyIDs[0] != key.KeyID {
		t.Fatalf("the refusal names keys %v (%v), want [%s]", body.KeyIDs, err, key.KeyID)
	}
	if err := o.store.RevokeAccessKey(t.Context(), key.KeyID, time.Now()); err != nil {
		t.Fatal(err)
	}
	wantCode(t, "delete once its keys are revoked", o.call("DELETE", iamPoliciesDir+policy, "", testAliceID), http.StatusNoContent)
}

func TestServiceAccountKeyNeedsIamCreateAccessKey(t *testing.T) {
	o := newIAMOrg(t)
	id := o.createAccount("deployer", testBobID)
	keys := accountsDir + id + "/keys/"
	for name, who := range map[string]string{"a developer": testDaveID, "a viewer": testErinID} {
		wantCode(t, "a key made by "+name, o.call("POST", keys, `{"name":"ci"}`, who), http.StatusForbidden)
	}
	listed := o.call("GET", keys, "", testBobID)
	wantCode(t, "list keys", listed, http.StatusOK)
	if strings.Contains(listed.Body.String(), "EXSK") {
		t.Fatalf("a refused create stored a key: %s", listed.Body.String())
	}
	wantCode(t, "a key made by an admin, who holds iam:CreateServiceAccountKey", o.call("POST", keys, `{"name":"ci"}`, testBobID), http.StatusCreated)
}
