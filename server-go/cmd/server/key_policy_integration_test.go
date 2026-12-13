//go:build integration

package main

import (
	"context"
	"net/http"
	"strings"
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

func TestAKeyListsOnlyWhatItsPolicyReachesInItsOwnOrg(t *testing.T) {
	w := newKeyPolicyWorld(t)
	hidden := w.project(w.owner, w.org, "keyhidden")
	document := `{"version":1,"statements":[{"effect":"allow","actions":["project:Get","database:Get"],"resources":["project/` +
		w.mine.container + `","project/` + w.mine.container + `/*"]}]}`
	reader, err := w.store.CreatePolicy(context.Background(), storage.PolicyDraft{OrgID: w.org, Name: "read-one", Document: []byte(document), CreatedBy: w.owner.id})
	if err != nil {
		t.Fatalf("create the key policy: %v", err)
	}
	w.enforce.on.Store(true)
	key := w.token(w.owner, map[string]any{"policyId": reader.ID}, true)

	for path, want := range map[string]string{"/api/projects": w.mine.container, "/api/provision/": w.mine.key} {
		code, body := w.call(key, http.MethodGet, path, "")
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("GET %s with the key: %d, want the project its policy names (%s): %s", path, code, want, body)
		}
		for _, leaked := range []string{hidden.container, hidden.key, w.elsewhere.container, w.elsewhere.key} {
			if strings.Contains(body, leaked) {
				t.Fatalf("GET %s with the key names %s, which its policy or its org does not reach: %s", path, leaked, body)
			}
		}
		code, body = w.call(w.owner.session, http.MethodGet, path, "")
		seen := strings.Contains(body, hidden.key) || strings.Contains(body, hidden.container)
		if code != http.StatusOK || !seen {
			t.Fatalf("GET %s with the owner's session: %d %s, want every project", path, code, body)
		}
	}
}
