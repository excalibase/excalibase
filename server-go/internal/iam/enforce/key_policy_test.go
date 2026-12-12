package enforce

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	testKeyPolicy = "pol-key"
	deployOnly    = `{"version":1,"statements":[{"effect":"allow","actions":["app:Deploy","project:Get"],"resources":["project/` + testContainer + `","project/` + testContainer + `/*"]}]}`
	projectDelete = "/api/projects/" + testContainer
)

func (w *world) KeyPolicy(_ context.Context, orgID, policyID string) (iam.Attachment, error) {
	if w.keyDocument == nil || orgID != testOrg || policyID != testKeyPolicy {
		return iam.Attachment{}, storage.ErrPolicyNotFound
	}
	return iam.Attachment{CustomID: policyID, Version: 1, Scope: iam.ScopeAll}, nil
}

func owner() []iam.Attachment {
	return []iam.Attachment{{Managed: "OwnerAccess", Scope: iam.ScopeAll}}
}

// serveKey sends the request with an access key of the person that carries the key policy of keyOrg.
func (c *call) serveKey(method, path, keyOrg string, inside http.HandlerFunc) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	ctx := auth.SetUser(request.Context(), person())
	ctx = auth.SetToken(ctx, &domain.AccessToken{UserID: testUser, KeyID: "EXCKTEST", TokenHash: "EXCKTEST", PolicyRef: testKeyPolicy, PolicyOrgID: keyOrg})
	recorder := httptest.NewRecorder()
	c.gate.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.reached = true
		if inside != nil {
			inside(w, r)
		}
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(recorder, request.WithContext(ctx))
	return recorder
}

func TestDeployOnlyKeyCannotDeleteTheProject(t *testing.T) {
	w := &world{attachments: owner(), keyDocument: []byte(deployOnly)}
	c := newCall(w, features.NewStatic(features.IAMEnforce))
	if recorder := c.serveKey(http.MethodDelete, projectDelete, testOrg, nil); c.reached || recorder.Code != http.StatusForbidden {
		t.Fatalf("an owner's deploy-only key deleting the project: %d, reached %v", recorder.Code, c.reached)
	}
	c = newCall(w, features.NewStatic(features.IAMEnforce))
	if recorder := c.serveKey(http.MethodGet, projectRead, testOrg, nil); !c.reached {
		t.Fatalf("the deploy-only key reading the project it deploys to: %d (%v)", recorder.Code, c.outcomes)
	}
}

func TestKeyPolicyWorksInItsOwnOrgOnlyAtTheGate(t *testing.T) {
	w := &world{attachments: owner(), keyDocument: []byte(deployOnly)}
	c := newCall(w, features.NewStatic(features.IAMEnforce))
	if recorder := c.serveKey(http.MethodGet, projectRead, "org-elsewhere", nil); c.reached || recorder.Code != http.StatusNotFound {
		t.Fatalf("a key of another org on its owner's project: %d, reached %v", recorder.Code, c.reached)
	}
}

func TestKeyPolicyNarrowsTheChecksBelowTheGate(t *testing.T) {
	w := &world{attachments: owner(), keyDocument: []byte(deployOnly)}
	c := newCall(w, features.NewStatic(features.IAMEnforce))
	var mayRead, mayDelete, memberElsewhere bool
	c.serveKey(http.MethodGet, projectRead, testOrg, func(_ http.ResponseWriter, r *http.Request) {
		standing := policyctx.From(r.Context()).ForProject(r.Context(), testUser, testContainer)
		mayRead, mayDelete = standing.May(authz.ProjectGet), standing.May(authz.ProjectDelete)
	})
	if !c.reached {
		t.Fatalf("the project read was refused: %v", c.outcomes)
	}
	if !mayRead || mayDelete {
		t.Fatalf("below the gate the key may read the project %v (want true) and delete the project %v (want false)", mayRead, mayDelete)
	}
	c = newCall(w, features.NewStatic(features.IAMEnforce))
	c.serveKey(http.MethodGet, "/api/auth/me", "org-elsewhere", func(_ http.ResponseWriter, r *http.Request) {
		memberElsewhere, _ = policyctx.From(r.Context()).ForOrg(r.Context(), testUser, testOrg).Member()
	})
	if !c.reached {
		t.Fatalf("a no-tenant route refused a key of another org: %v", c.outcomes)
	}
	if memberElsewhere {
		t.Fatal("below the gate a key of another org counts as a member of this one")
	}
}

func TestPolicyKeyIsRefusedWhilePoliciesDoNotDecide(t *testing.T) {
	w := &world{attachments: owner(), keyDocument: []byte(deployOnly)}
	c := newCall(w, features.NewStatic())
	if recorder := c.serveKey(http.MethodGet, projectRead, testOrg, nil); c.reached || recorder.Code != http.StatusForbidden {
		t.Fatalf("a policy key with the policies off: %d, reached %v; its owner's roles would decide instead", recorder.Code, c.reached)
	}
	if recorder := c.serve(http.MethodGet, projectRead, person()); !c.reached || recorder.Code != http.StatusNoContent {
		t.Fatalf("a session with the policies off: %d, reached %v", recorder.Code, c.reached)
	}
}

func TestKeyPolicyThatCannotBeReadIsA503(t *testing.T) {
	w := &world{attachments: owner()}
	c := newCall(w, features.NewStatic(features.IAMEnforce))
	if recorder := c.serveKey(http.MethodGet, projectRead, testOrg, nil); c.reached || recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("a key whose policy cannot be read: %d, reached %v", recorder.Code, c.reached)
	}
}
