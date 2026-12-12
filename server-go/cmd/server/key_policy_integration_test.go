//go:build integration

package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// keyPolicyWorld is an owner with a project in two orgs and a deploy-only policy in the first.
type keyPolicyWorld struct {
	*pgWorld
	owner           *pgPerson
	org, policy     string
	mine, elsewhere pgProject
}

func newKeyPolicyWorld(t *testing.T) *keyPolicyWorld {
	t.Helper()
	w := newPGWorld(t)
	owner, otherOwner := w.signUp("keyowner"), w.signUp("keyother")
	org, other := w.createOrg(owner, "key-org"), w.createOrg(otherOwner, "key-other")
	mine, elsewhere := w.project(owner, org, "keyapp"), w.project(otherOwner, other, "keyelse")
	w.join(other, otherOwner, owner, "admin")
	document := `{"version":1,"statements":[{"effect":"allow","actions":["project:Get","app:Deploy"],"resources":["project/` +
		mine.container + `","project/` + mine.container + `/*"]}]}`
	policy, err := w.store.CreatePolicy(context.Background(), storage.PolicyDraft{OrgID: org, Name: "deploy-only", Document: []byte(document), CreatedBy: owner.id})
	if err != nil {
		t.Fatalf("create the key policy: %v", err)
	}
	return &keyPolicyWorld{pgWorld: w, owner: owner, org: org, policy: policy.ID, mine: mine, elsewhere: elsewhere}
}

func TestDeployOnlyKeyCannotDeleteTheProject(t *testing.T) {
	w := newKeyPolicyWorld(t)
	w.enforce.on.Store(true)
	key := w.token(w.owner, map[string]any{"policyId": w.policy}, true)

	if code, body := w.call(key, http.MethodGet, "/api/projects/"+w.mine.container+"/services", ""); code != http.StatusOK {
		t.Fatalf("the key reading the project its policy names: %d %s", code, body)
	}
	if code, _ := w.call(key, http.MethodDelete, "/api/projects/"+w.mine.container, ""); code != http.StatusForbidden {
		t.Fatalf("the owner's deploy-only key deleting the project: %d, want 403", code)
	}
	if code, _ := w.call(key, http.MethodGet, "/api/projects/"+w.elsewhere.container+"/services", ""); code != http.StatusNotFound {
		t.Fatalf("the key on its owner's project in another org: %d, want 404", code)
	}
	if code, _ := w.call(w.owner.session, http.MethodGet, "/api/projects/"+w.elsewhere.container+"/services", ""); code != http.StatusOK {
		t.Fatalf("the owner's own session on that project: %d", code)
	}

	w.enforce.on.Store(false)
	if code, _ := w.call(key, http.MethodGet, "/api/projects/"+w.mine.container+"/services", ""); code != http.StatusForbidden {
		t.Fatalf("a policy key while the policies do not decide: %d, want 403", code)
	}
}
