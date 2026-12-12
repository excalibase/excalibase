package handler

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	keyPolicyA     = "pol-aaaa"
	keyPolicyB     = "pol-bbbb"
	keyPolicyOrg   = "org-keys"
	fieldPolicyID  = "policyId"
	bodyPolicyKeyA = `{"name":"deploy","scopes":["write"],"policyId":"` + keyPolicyA + `"}`
	bodyPolicyKeyB = `{"name":"deploy","scopes":["write"],"policyId":"` + keyPolicyB + `"}`
	bodyNoPolicy   = `{"name":"ci","scopes":["write"]}`
)

// keyPolicies is the fake of the store's key policy lookup: policy id to org, for members only.
type keyPolicies map[string]string

func (p keyPolicies) KeyPolicyOrg(_ context.Context, policyID, _ string) (string, error) {
	if orgID, found := p[policyID]; found {
		return orgID, nil
	}
	return "", storage.ErrPolicyNotFound
}

type policyKeyFixture struct {
	*keyFixture
	store   keyStore
	handler *AuthHandler
}

func newPolicyKeyFixture(t *testing.T, flags ...features.Feature) *policyKeyFixture {
	t.Helper()
	us, base, audit := newMockUserStore(), newMockTokenStore(), &mockAudit{}
	now := time.Now()
	us.users[tokenUser] = &domain.User{ID: tokenUser, Username: testutil.FixtureToken("alice"), Role: "user", Active: true, CreatedAt: &now}
	store := keyStore{base}
	h := NewAuthHandler(us, store)
	h.SetAuditLog(audit)
	if flags == nil {
		flags = []features.Feature{features.AccessKeys, features.IAMEnforce}
	}
	h.SetAccessKeyFlags(features.NewStatic(flags...))
	h.SetKeyPolicies(keyPolicies{keyPolicyA: keyPolicyOrg, keyPolicyB: keyPolicyOrg})
	session := testutil.FixtureToken(keyOwnerSessionRaw)
	base.tokens[auth.HashToken(session)] = &domain.AccessToken{
		TokenHash: auth.HashToken(session), TokenPrefix: auth.TokenPrefix(session), UserID: tokenUser, Name: "session", Scopes: auth.ScopeSession, CreatedAt: &now,
	}
	r := chi.NewRouter()
	r.Use(auth.ExtractAuth(&keyStoreLookup{storeLookup: storeLookup{us: us, ts: base}, keys: store}))
	r.Get(routeAuthMe, h.Me)
	r.With(auth.RequireAuth).Route(routeTokens, func(r chi.Router) {
		r.Post("/", h.CreateToken)
		r.Delete("/{tokenHash}", h.RevokeToken)
		r.Post("/{tokenHash}"+rotateSuffix, h.RotateToken)
	})
	return &policyKeyFixture{keyFixture: &keyFixture{r: r, ts: base, audit: audit, session: session}, store: store, handler: h}
}

// mint creates a key with the session and returns its ID and the bearer string.
func (f *policyKeyFixture) mint(t *testing.T, body string) (string, string) {
	t.Helper()
	resp := f.create(t, body)
	return resp[fieldAccessKeyID].(string), resp[fieldToken].(string)
}

func (f *policyKeyFixture) stored(t *testing.T, keyID string) *domain.AccessToken {
	t.Helper()
	key, _ := f.store.FindByAccessKeyID(context.Background(), keyID)
	if key == nil {
		t.Fatalf("key %s is not stored", keyID)
	}
	return key
}

// legacy stores an all-purpose bearer token of the same person and returns its route id.
func (f *policyKeyFixture) legacy() string {
	now := time.Now()
	raw := "excb_policykeysibling"
	f.ts.tokens[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw), UserID: tokenUser, Name: "old", CreatedAt: &now}
	return auth.HashToken(raw)
}

func wantStatus(t *testing.T, what string, w interface {
	Result() *http.Response
}, want int) {
	t.Helper()
	if got := w.Result().StatusCode; got != want {
		t.Fatalf("%s answered %d, want %d", what, got, want)
	}
}

func TestPolicyKeyCannotMintWiderKey(t *testing.T) {
	f := newPolicyKeyFixture(t)
	keyID, bearer := f.mint(t, bodyPolicyKeyA)
	if key := f.stored(t, keyID); key.PolicyRef != keyPolicyA || key.PolicyOrgID != keyPolicyOrg {
		t.Fatalf("minted key carries policy %q of %q", key.PolicyRef, key.PolicyOrgID)
	}

	wantStatus(t, "a policy key minting a key with another policy", doAuthRequest(f.r, "POST", routeTokens+"/", bearer, bodyPolicyKeyB), http.StatusForbidden)
	wantStatus(t, "a policy key minting a key with more scopes", doAuthRequest(f.r, "POST", routeTokens+"/", bearer, `{"name":"x","scopes":["admin"]}`), http.StatusForbidden)

	w := doAuthRequest(f.r, "POST", routeTokens+"/", bearer, bodyNoPolicy)
	if w.Code != http.StatusCreated {
		t.Fatalf("a policy key minting with no policy named: "+statusFmt, w.Code, w.Body.String())
	}
	child := decodeBody(t, w.Body.String())
	if key := f.stored(t, child[fieldAccessKeyID].(string)); key.PolicyRef != keyPolicyA || key.PolicyOrgID != keyPolicyOrg {
		t.Fatalf("a key minted by a policy key carries %q, want its maker's %q: it would be a full key", key.PolicyRef, keyPolicyA)
	}
	if child[fieldPolicyID] != keyPolicyA {
		t.Fatalf("the answer does not name the policy: %v", child)
	}
}

func TestPolicyKeyCannotRotateBroaderSibling(t *testing.T) {
	f := newPolicyKeyFixture(t)
	fullID, _ := f.mint(t, bodyNoPolicy)
	ownID, bearer := f.mint(t, bodyPolicyKeyA)
	wantStatus(t, "a policy key rotating a full key", doAuthRequest(f.r, "POST", routeTokens+"/"+fullID+rotateSuffix, bearer, bodyEmpty), http.StatusForbidden)
	wantStatus(t, "a policy key rotating a legacy token", doAuthRequest(f.r, "POST", routeTokens+"/"+f.legacy()+rotateSuffix, bearer, bodyEmpty), http.StatusForbidden)

	other := f.stored(t, fullID)
	f.ts.tokens[fullID] = &domain.AccessToken{
		TokenHash: other.TokenHash, TokenPrefix: other.TokenPrefix, KeyID: other.KeyID, UserID: tokenUser, Name: "other",
		SecretHash: other.SecretHash, Status: domain.TokenStatusActive, ExpiresAt: other.ExpiresAt, CreatedAt: other.CreatedAt,
		PolicyRef: keyPolicyB, PolicyOrgID: keyPolicyOrg,
	}
	wantStatus(t, "a policy key rotating a key of another policy", doAuthRequest(f.r, "POST", routeTokens+"/"+fullID+rotateSuffix, bearer, bodyEmpty), http.StatusForbidden)
	wantStatus(t, "a policy key rotating itself", doAuthRequest(f.r, "POST", routeTokens+"/"+ownID+rotateSuffix, bearer, bodyEmpty), http.StatusCreated)
}

func TestRotationKeepsThePolicy(t *testing.T) {
	f := newPolicyKeyFixture(t)
	keyID, _ := f.mint(t, bodyPolicyKeyA)
	w := doAuthRequest(f.r, "POST", routeTokens+"/"+keyID+rotateSuffix, f.session, bodyEmpty)
	if w.Code != http.StatusCreated {
		t.Fatalf("rotate: "+statusFmt, w.Code, w.Body.String())
	}
	rotated := decodeBody(t, w.Body.String())
	fresh := f.stored(t, rotated[fieldAccessKeyID].(string))
	if fresh.PolicyRef != keyPolicyA || fresh.PolicyOrgID != keyPolicyOrg {
		t.Fatalf("the rotated key carries %q of %q, want %q of %q", fresh.PolicyRef, fresh.PolicyOrgID, keyPolicyA, keyPolicyOrg)
	}
	if me := doAuthRequest(f.r, "GET", routeAuthMe, rotated[fieldToken].(string), bodyEmpty); me.Code != http.StatusOK {
		t.Fatalf("the rotated policy key does not authenticate: %d", me.Code)
	}
}

func TestPolicyKeyCannotRevokeBroaderSibling(t *testing.T) {
	f := newPolicyKeyFixture(t)
	fullID, _ := f.mint(t, bodyNoPolicy)
	_, bearer := f.mint(t, bodyPolicyKeyA)
	wantStatus(t, "a policy key revoking a full key", doAuthRequest(f.r, "DELETE", routeTokens+"/"+fullID, bearer, bodyEmpty), http.StatusForbidden)
	wantStatus(t, "a policy key revoking a legacy token", doAuthRequest(f.r, "DELETE", routeTokens+"/"+f.legacy(), bearer, bodyEmpty), http.StatusForbidden)
	if f.stored(t, fullID).IsRevoked() {
		t.Fatal("the full key was revoked by a narrower one")
	}
	wantStatus(t, "the session revoking the full key", doAuthRequest(f.r, "DELETE", routeTokens+"/"+fullID, f.session, bodyEmpty), http.StatusOK)
	siblingID, _ := f.mint(t, bodyPolicyKeyA)
	wantStatus(t, "a policy key revoking a key of its own policy", doAuthRequest(f.r, "DELETE", routeTokens+"/"+siblingID, bearer, bodyEmpty), http.StatusOK)
}

func TestManagedPolicyCannotBeAKeyPolicyThroughTheAPI(t *testing.T) {
	f := newPolicyKeyFixture(t)
	for _, managed := range []string{"AdminAccess", "DeveloperAccess", "ViewerAccess", "OwnerAccess"} {
		w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, fmt.Sprintf(`{"name":"k","scopes":["write"],"policyId":%q}`, managed))
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "custom policy") {
			t.Fatalf("key with managed policy %s: "+statusFmt+", want 400 that says to copy it into a custom policy", managed, w.Code, w.Body.String())
		}
	}
}

func TestKeyPolicyOfAnotherOrgLooksUnknown(t *testing.T) {
	f := newPolicyKeyFixture(t)
	unknown := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, `{"name":"k","scopes":["write"],"policyId":"pol-notmine"}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("a policy the caller cannot see: "+statusFmt+", want 404", unknown.Code, unknown.Body.String())
	}
}

func TestKeyPolicyNeedsPoliciesToDecide(t *testing.T) {
	for name, flags := range map[string][]features.Feature{
		"policies not enforced": {features.AccessKeys},
		"access keys off":       {features.IAMEnforce},
	} {
		f := newPolicyKeyFixture(t, flags...)
		if w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bodyPolicyKeyA); w.Code != http.StatusBadRequest {
			t.Fatalf("%s: a key policy answered "+statusFmt+", want 400", name, w.Code, w.Body.String())
		}
	}
}

func TestPolicyKeyCannotMintForAServicePrincipal(t *testing.T) {
	f := newPolicyKeyFixture(t)
	w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, `{"name":"k","policyId":"`+keyPolicyA+`","userId":"svc-x","permissions":["vault:read"]}`)
	if w.Code < http.StatusBadRequest || w.Code == http.StatusCreated {
		t.Fatalf("a service token with a key policy: "+statusFmt, w.Code, w.Body.String())
	}
}

func TestKeyPolicyAndProjectMustBeOfOneOrg(t *testing.T) {
	f := newPolicyKeyFixture(t)
	instances, orgs := fakestore.NewInstances(), fakestore.NewOrgs()
	for project, org := range map[string]string{"proj-home": keyPolicyOrg, "proj-elsewhere": "org-elsewhere"} {
		instances.Items[project] = &domain.DatabaseInstance{ProjectID: project, OrgID: org, Status: "ACTIVE"}
		orgs.AddMember(org, tokenUser, domain.OrgRoleOwner)
	}
	f.handler.SetInstanceStore(instances)
	f.handler.SetOrgStore(orgs)
	bound := func(project string) string {
		return `{"name":"deploy","scopes":["write"],"policyId":"` + keyPolicyA + `","projectId":"` + project + `"}`
	}
	w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bound("proj-elsewhere"))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("a key with a policy of one org bound to a project of another: "+statusFmt+", want 400", w.Code, w.Body.String())
	}
	if w := doAuthRequest(f.r, "POST", routeTokens+"/", f.session, bound("proj-home")); w.Code != http.StatusCreated {
		t.Fatalf("a key with a policy bound to a project of the same org: "+statusFmt, w.Code, w.Body.String())
	}
}
