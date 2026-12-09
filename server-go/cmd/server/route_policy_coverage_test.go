package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"fmt"
	"github.com/excalibase/provisioning-poc/internal/adminaccess"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
	"github.com/tus/tusd/v2/pkg/filestore"
	tusd "github.com/tus/tusd/v2/pkg/handler"
	"github.com/tus/tusd/v2/pkg/memorylocker"
)

// EXC-395: internal/routepolicy declares, for every route this server mounts,
// who may call it and what resolves their right to the resource in the path.
// This file is what keeps that table honest: it walks the REAL router built by
// buildRouter and fails when a mounted route has no row, when a row matches no
// mounted route, and when driving the router with synthetic principals
// contradicts what the row declares.
//
// Adding a route without adding a row breaks these tests.

const (
	policyViewerID   = "viewer-a"
	policyAdminID    = "orgadmin-a"
	policyOwnerID    = "owner-a"
	policyBoundID    = "bound-a"
	policySvcAuthID  = "svc-auth-policy"
	policySvcGqlID   = "svc-graphql-policy"
	policySvcBootID  = "svc-bootstrap-policy"
	policyOtherOrgID = "member-b"
)

// principal pairs a routepolicy.Principal with the bearer token that makes the
// real router see it that way.
type principal struct {
	routepolicy.Principal
	token string
}

// gateRefusalBodies is the complete set of bodies the authorization layers
// emit, matched exactly. Exactness is the point: a handler's own
// "project not found" 404 must never be read as a gate refusal, and a gate
// refusal must never be read as the handler answering.
var gateRefusalBodies = map[string]bool{
	`{"error":"authentication required"}`:                                          true,
	`{"code":"token_expired","error":"token expired"}`:                             true,
	`{"error":"unauthenticated"}`:                                                  true,
	`{"error":"project not found"}`:                                                true,
	`{"error":"insufficient project role"}`:                                        true,
	`{"error":"insufficient permissions"}`:                                         true,
	`{"error":"token lacks required scope: write"}`:                                true,
	`{"error":"this route requires a session or an unrestricted token"}`:           true,
	`{"error":"a token bound to one project cannot create projects"}`:              true,
	`{"error":"this route requires a signed-in session"}`:                          true,
	`{"error":"this route requires a write-capable credential"}`:                   true,
	`{"error":"token is not permitted to call this endpoint"}`:                     true,
	`{"error":"a deploy token may only deploy its own site and read its deploys"}`: true,
	`{"error":"a metrics key may only read its own project's metrics"}`:            true,
	// Refusals the handlers write themselves, in their own words.
	`{"error":"org not found","status":404}`:                                                             true,
	`{"error":"insufficient permissions","status":403}`:                                                  true,
	`{"error":"only org owner can delete","status":403}`:                                                 true,
	`{"error":"unauthorized","status":401}`:                                                              true,
	`{"error":"auth required","status":401}`:                                                             true,
	`{"error":"internal route not configured","status":503}`:                                             true,
	`{"error":"the admin console needs a signed-in session, not an access token","status":403}`:          true,
	`{"error":"accepting the credit terms needs a signed-in session, not an access token","status":403}`: true,
	// The in-cluster-only gate answers like an unmounted route.
	`404 page not found`: true,
	// The end-user function gate: no studio credential is an end-user JWT.
	`{"error":"missing or invalid Authorization header","status":401}`: true,
}

// gateRefusalPrefixes are the refusals whose text names why the presented
// credential was rejected. Only enforceJWT writes this prefix, and it writes
// nothing else — the reason varies with the token, the refusal does not.
var gateRefusalPrefixes = []string{`{"error":"invalid jwt: `}

func isGateRefusal(body string) bool {
	body = strings.TrimSpace(body)
	if gateRefusalBodies[body] {
		return true
	}
	for _, prefix := range gateRefusalPrefixes {
		if strings.HasPrefix(body, prefix) {
			return true
		}
	}
	return false
}

// policyRouter builds the production router in cloud mode with every optional
// feature wired, so the walk sees the maximal mount rather than whichever
// subset a given deployment enables.
func policyRouter(t *testing.T) (*policyHarness, []principal) {
	t.Helper()
	return policyRouterWith(t, func(*domain.DatabaseInstance) {})
}

// policyRouterWith is policyRouter with org A's project shaped by shape
// before every request.
func policyRouterWith(t *testing.T, shape func(*domain.DatabaseInstance)) (*policyHarness, []principal) {
	t.Helper()
	return policyRouterTweaked(t, shape, func(*handlerDeps) {})
}

// policyRouterTweaked is policyRouterWith with the handler dependencies changed before the router is built.
func policyRouterTweaked(t *testing.T, shape func(*domain.DatabaseInstance), tweak func(*handlerDeps)) (*policyHarness, []principal) {
	t.Helper()
	instances := fakestore.NewInstances()
	seedProjects := func() {
		projectA := &domain.DatabaseInstance{ProjectID: matrixProjectA, OrgID: matrixOrgA, Status: "ACTIVE"}
		shape(projectA)
		instances.Items[matrixProjectA] = projectA
		instances.Items[matrixProjectB] = &domain.DatabaseInstance{ProjectID: matrixProjectB, OrgID: matrixOrgB, Status: "ACTIVE"}
	}
	seedProjects()

	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	platform.AddMember(matrixOrgA, policyViewerID, domain.OrgRoleViewer)
	platform.AddMember(matrixOrgA, matrixDevID, domain.OrgRoleDeveloper)
	platform.AddMember(matrixOrgA, policyAdminID, domain.OrgRoleAdmin)
	platform.AddMember(matrixOrgA, policyOwnerID, domain.OrgRoleOwner)
	platform.AddMember(matrixOrgA, policyBoundID, domain.OrgRoleAdmin)
	platform.AddMember(matrixOrgB, policyOtherOrgID, domain.OrgRoleDeveloper)

	functions := edgefn.NewFunctionStore(t.TempDir())
	seedPolicyFunction(t, functions)

	cfg := config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}
	deps := policyDeps(t, instances, platform, functions)
	// The matrix tests who each route admits, not the admin host's fence, which
	// admin_host_wiring_test.go covers: leave the console reachable on any host.
	deps.adminGateOverride = &adminaccess.GateConfig{}
	tweak(deps)
	router := buildRouter(cfg, platform, instances, deps)
	principals := policyPrincipals(platform)
	reseed := func() {
		policyPrincipals(platform)
		seedProjects()
		seedPolicyFunction(t, functions)
	}
	return &policyHarness{router: router, reseed: reseed, platform: platform}, principals
}

// policyHarness drives the real router. Reseeding before every request is not
// a convenience: /api/auth/logout, the token-revocation routes and the project
// teardown are part of the surface under test, and a matrix that let them
// revoke its own credentials or claim its own project would report 401 and 409
// for every row that happened to run after them.
type policyHarness struct {
	router   http.Handler
	reseed   func()
	platform *fakePlatform
}

func (h *policyHarness) request(method, path, token string) (int, string) {
	h.reseed()
	// The runtime metadata callback names its project in the body rather than
	// the path; without it the route answers 400 before authenticating.
	req := httptest.NewRequest(method, path, strings.NewReader(policyRequestBody(method, path)))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	serve := h.router
	if path == "/metrics" {
		// A scrape arrives on the in-cluster listener; the public one answers 404 (metrics_listener_test.go).
		serve = custommw.MarkInternalListener(h.router)
	}
	serve.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// policyRequestBody is what a request carries. The two routes that name their org in the body get one that
// names org A, as a client's would, so the handler reaches the check against it.
func policyRequestBody(method, path string) string {
	switch {
	case method == http.MethodPost && path == "/api/projects":
		return `{"orgId":"` + matrixOrgA + `","name":"shop"}`
	case method == http.MethodPost && path == "/api/provision/":
		return `{"projectName":"shop","orgId":"` + matrixOrgA + `","databaseType":"POSTGRESQL","postgresVersion":"17"}`
	}
	return `{"projectId":"` + matrixProjectA + `"}`
}

// policyPrincipals registers each synthetic caller's user row and credential
// and returns them paired with the bearer token to send.
func policyPrincipals(platform *fakePlatform) []principal {
	out := []principal{{Principal: routepolicy.Principal{Name: "anonymous", Anonymous: true}}}
	add := func(p routepolicy.Principal, userID, role string, tok domain.AccessToken) {
		platform.Users[userID] = &domain.User{ID: userID, Role: role, Active: true}
		raw := testutil.FixtureToken(p.Name)
		tok.TokenHash = auth.HashToken(raw)
		tok.UserID = userID
		platform.ByHash[tok.TokenHash] = &tok
		out = append(out, principal{Principal: p, token: raw})
	}
	session := domain.AccessToken{Scopes: auth.ScopeSession}
	add(routepolicy.Principal{Name: "orgViewer", OrgRole: domain.OrgRoleViewer}, policyViewerID, "user", session)
	add(routepolicy.Principal{Name: "orgDeveloper", OrgRole: domain.OrgRoleDeveloper}, matrixDevID, "user", session)
	add(routepolicy.Principal{Name: "orgAdmin", OrgRole: domain.OrgRoleAdmin}, policyAdminID, "user", session)
	add(routepolicy.Principal{Name: "orgOwner", OrgRole: domain.OrgRoleOwner}, policyOwnerID, "user", session)
	add(routepolicy.Principal{Name: "otherOrgMember"}, policyOtherOrgID, "user", session)
	add(routepolicy.Principal{Name: "platformAdmin", PlatformAdmin: true}, matrixAdminID, "platform_admin", session)
	add(routepolicy.Principal{Name: "platformAdminReadOnlyPAT", PlatformAdmin: true, ReadOnly: true, Restricted: true},
		matrixAdminID+"-ro", "platform_admin", domain.AccessToken{Scopes: auth.ScopeRead})
	// The EXC-543 caller: an org admin's read-only PAT, which reaches every
	// read yet must not be handed the credential that lets it write.
	add(routepolicy.Principal{Name: "orgAdminReadOnlyPAT", OrgRole: domain.OrgRoleAdmin, ReadOnly: true, Restricted: true},
		policyAdminID, "user", domain.AccessToken{Scopes: auth.ScopeRead})
	add(routepolicy.Principal{Name: "patBoundToOtherProject", OrgRole: domain.OrgRoleAdmin, Restricted: true, ForeignProject: true},
		policyBoundID, "user", domain.AccessToken{ProjectID: matrixProjectB})
	// A PAT bound to the very project in the path, and an unbound write-scoped
	// one (what Studio makes for automation).
	add(routepolicy.Principal{Name: "patBoundToThisProject", OrgRole: domain.OrgRoleAdmin, Restricted: true, BoundSameProject: true},
		policyAdminID, "user", domain.AccessToken{ProjectID: matrixProjectA})
	add(routepolicy.Principal{Name: "scopedWritePAT", OrgRole: domain.OrgRoleAdmin, Restricted: true},
		policyAdminID, "user", domain.AccessToken{Scopes: auth.ScopeRead + "," + auth.ScopeWrite})
	// Credentials as wide as a session that are not one: an unscoped legacy
	// token. Session-only routes (two-step sign-in, the admin console) refuse it.
	add(routepolicy.Principal{Name: "orgAdminLegacyPAT", OrgRole: domain.OrgRoleAdmin, NonSession: true},
		policyAdminID, "user", domain.AccessToken{})
	add(routepolicy.Principal{Name: "platformAdminLegacyPAT", PlatformAdmin: true, NonSession: true},
		matrixAdminID+"-legacy", "platform_admin", domain.AccessToken{})
	// A platform admin holding a project-bound PAT: every platform permission,
	// yet a credential narrowed to one tenant. The routes that hand out or
	// destroy platform-wide authority must refuse it.
	add(routepolicy.Principal{Name: "platformAdminBoundPAT", PlatformAdmin: true, Restricted: true, ForeignProject: true},
		matrixAdminID+"-bound", "platform_admin", domain.AccessToken{ProjectID: matrixProjectB})
	// EXC-620: a site's CI deploy token, made by the org-A developer for site
	// "x" of project A, the site every {siteId} in the matrix renders as.
	out = append(out, principal{Principal: routepolicy.Principal{Name: "siteDeployToken", OrgRole: domain.OrgRoleDeveloper,
		Restricted: true, SiteDeployToken: true}, token: policyDeployToken})
	// EXC-657: an org admin's metrics key for project A, read-only and default-deny.
	add(routepolicy.Principal{Name: "metricsKey", OrgRole: domain.OrgRoleAdmin, ReadOnly: true, Restricted: true, MetricsKey: true},
		policyAdminID, "user", domain.AccessToken{Scopes: auth.ScopeMetricsRead, ProjectID: matrixProjectA})
	addCapability(platform, &out, "svcAuthToken", policySvcAuthID, chartPermissions[svcAuth])
	addCapability(platform, &out, "svcBootstrapToken", policySvcBootID, chartPermissions[svcBootstrap])
	addCapability(platform, &out, "svcGraphqlToken", policySvcGqlID, chartPermissions[svcGraphql])
	return out
}

func addCapability(platform *fakePlatform, out *[]principal, name, userID string, perms []string) {
	platform.Users[userID] = &domain.User{ID: userID, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	raw := testutil.FixtureToken(name)
	platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{
		Name: name, UserID: userID, TokenHash: auth.HashToken(raw), Permissions: perms,
	}
	*out = append(*out, principal{
		Principal: routepolicy.Principal{Name: name, PlatformAdmin: true, Capabilities: perms},
		token:     raw,
	})
}

// policyDeps wires every handler whose mount is conditional, so the walk sees
// the storage, vault, resumable-upload, edge-function and mail-relay routes a
// fully configured deployment mounts. Handlers whose internals the matrix does
// not exercise stay on the shared matrixDeps wiring.
func policyDeps(t *testing.T, instances *fakestore.Instances, platform *fakePlatform, functions *edgefn.FunctionStore) *handlerDeps {
	t.Helper()
	deps := matrixDeps(t, instances)
	users, tokens := fakestore.NewUsers(), &policyTokenStore{Tokens: platform.Tokens}
	for id, u := range platform.Users {
		users.Add(&domain.User{ID: id, Role: u.Role, Active: true})
	}
	deps.orgHandler = newOrgHandler2(platform.Orgs, users, instances)
	// Creating a database checks the caller against the org the body names, as production's handler does.
	deps.provHandler = handler.NewProvisioningHandler(service.NewProvisioningService(instances, provisioner.NewFactory(), k8s.NewMockClient()), platform.Orgs)
	deps.creditsHandler = matrixCreditsHandler(platform)
	deps.planBudgetHandler = matrixPlanBudgetHandler(platform)
	deps.retainedBackups = handler.NewRetainedBackupsHandler(matrixHeldBackups{}, platform)
	withPlatformContainers(deps, platform)
	deps.authHandler = handler.NewAuthHandler(users, tokens)
	deps.svcAcctHandler = handler.NewServiceAccountHandler(users, tokens, nil)
	deps.realtimeHandler = handler.NewRealtimeHandler(instances, platform.Orgs, nil)
	deps.fnHandler = policyFunctionHandler(t, instances, functions)
	deps.storageHandler = policyStorageHandler(t, instances)
	deps.documentsHandler = handler.NewDocumentBrowserHandler(docbrowser.NewService(
		docbrowser.NewGatewayConnector(docbrowser.GatewayConnectorConfig{Projects: instances}), docbrowser.Options{}))
	deps.vaultHandler = policyVaultHandler(t)
	deps.internalEmail = handler.NewInternalEmailHandler(&countingSender{})
	deps.emailTokensHandler = handler.NewEmailTokensHandler(offlineDB(t), nil, nil, "", "")
	deps.capDeps = &capacityDeps{k8sClient: k8s.NewMockClient(), store: instances}
	deps.siteDeployTokens = policyDeployTokens{}
	deps.s3KeysHandler = handler.NewS3KeysHandler(policyS3Keys{}, "https://s3.example.test")
	// The matrix fires thousands of requests as the same user against the same
	// project; the production limits would answer 429 instead of the
	// authorization outcome under test.
	deps.rlUnauth = custommw.RateLimit(custommw.PerIP, 1_000_000, time.Minute)
	deps.rlStatus = custommw.RateLimit(custommw.PerIP, 1_000_000, time.Minute)
	deps.rlAuthed = custommw.RateLimit(custommw.PerUser, 1_000_000, time.Minute)
	deps.rlDataPlane = custommw.RateLimit(custommw.PerProjectAndUser, 1_000_000, time.Second)
	// The mail budget is production's, because a test that raised it would
	// stop asserting the one thing that route's limiter is for.
	deps.rlMailSend = custommw.RateLimit(custommw.PerUser, 5, time.Hour)
	deps.rlTokenCreate = newTokenCreateLimiter(ratelimit.NewMemory())
	deps.rlOrgCreate = newOrgCreateLimiter(ratelimit.NewMemory())
	return deps
}

// newOrgHandler2 mirrors production's newOrgHandler for the fakes, which
// implement the two stores separately rather than as one platform store.
func newOrgHandler2(orgs *fakestore.Orgs, users *fakestore.Users, instances *fakestore.Instances) *handler.OrgHandler {
	h := handler.NewOrgHandler(orgs, users)
	configureOrgHandler(h, instances, goodStandingGuard(instances), nil, nil)
	return h
}

// offlineDB is a *sql.DB that never connects. The email-token handler needs a
// non-nil handle; a failed query is a 500, which is not a gate refusal.
func offlineDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "postgres://offline:offline@127.0.0.1:1/offline")
	if err != nil {
		t.Fatalf("open offline db: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// seedPolicyFunction deploys the function the /functions/v1 rows are driven
// against. concreteRequestPath renders {fnId} and the /http/* wildcard as "x",
// so an httpAction called "x" is what makes those routes reach their JWT gate
// instead of answering "function not found" — an empty store would never run
// the gate the row asserts. It is re-seeded before every request because
// DELETE /api/projects/{projectId}/functions/{fnId} is itself part of the
// surface under test and removes it.
func seedPolicyFunction(t *testing.T, store *edgefn.FunctionStore) {
	t.Helper()
	if err := store.Save(&edgefn.Function{
		ProjectID: matrixProjectA,
		ID:        "x",
		Name:      "x",
		// Kind is stamped from the bundle, not from this field, so the source
		// has to declare it for the /http/* route to match.
		Files:  []edgefn.File{{Path: "index.ts", Content: `export default { kind: "httpAction", handler: async () => new Response("ok") }`}},
		Active: true,
	}); err != nil {
		t.Fatalf("seed function: %v", err)
	}
}

func policyFunctionHandler(t *testing.T, instances *fakestore.Instances, store *edgefn.FunctionStore) *handler.FunctionHandler {
	t.Helper()
	h := handler.NewFunctionHandler(store, nil, nil, instances, nil, "")
	// Without a signing key the JWT gate cannot tell a bad token from a broken
	// deployment and answers 503; with one, every credential this matrix holds
	// is rejected as what it is — not an end-user JWT.
	h.SetVault(policySigningVault(t))
	// The matrix fires every method of every principal at the two public
	// function routes; the production per-project burst would answer 429.
	h.SetRateLimit(1_000_000, 1_000_000)
	// Mounting the runtime secret is what makes the /internal routes answer
	// 401 to a caller without it rather than "not configured".
	h.SetK8sClient(k8s.NewMockClient(), "runtime:test", "policy-runtime-secret")
	return h
}

// policySigningVault serves one secret: the EC public key the function JWT
// gate verifies end-user tokens against.
func policySigningVault(t *testing.T) vaultclient.VaultClient {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&policySigningKey(t).PublicKey)
	if err != nil {
		t.Fatalf("marshal signing key: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	return &signingKeyVault{pem: string(pemBytes)}
}

var (
	policySigningKeyOnce sync.Once
	policySigningKeyPair *ecdsa.PrivateKey
)

// policySigningKey is the one key the matrix signs end-user tokens with and
// the function JWT gate verifies them against.
func policySigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	policySigningKeyOnce.Do(func() {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("generate signing key: %v", err)
		}
		policySigningKeyPair = key
	})
	return policySigningKeyPair
}

// signingKeyVault answers the one path the JWT gate reads and refuses the rest.
type signingKeyVault struct {
	vaultclient.VaultClient
	pem string
}

func (v *signingKeyVault) Get(path string) (map[string]string, error) {
	if path != "pki/signing/public" {
		return nil, fmt.Errorf("%w: %s", vault.ErrNotFound, path)
	}
	return map[string]string{"key": v.pem}, nil
}

func (v *signingKeyVault) Sealed() bool { return false }

func policyStorageHandler(t *testing.T, instances *fakestore.Instances) *handler.StorageHandler {
	t.Helper()
	h := handler.NewStorageHandler(nil, instances)
	composer := tusd.NewStoreComposer()
	filestore.New(t.TempDir()).UseIn(composer)
	memorylocker.New().UseIn(composer)
	if err := h.EnableResumableUploads(composer); err != nil {
		t.Fatalf("enable resumable uploads: %v", err)
	}
	return h
}

func policyVaultHandler(t *testing.T) *handler.VaultHandler {
	t.Helper()
	localVault, err := newLocalVault(vault.NewMemoryStore(), true, filepath.Join(t.TempDir(), "unseal.key"), "")
	if err != nil {
		t.Fatalf("newLocalVault: %v", err)
	}
	t.Cleanup(func() { localVault.Close() })
	return handler.NewVaultHandler(localVault)
}

// policyDeployToken is the raw deploy token the siteDeployToken principal sends.
const policyDeployToken = sites.DeployTokenPrefix + "policy-matrix"

// policyS3Keys answers every S3 key call with nothing in particular: the
// matrix asserts who reaches the routes, not what they do.
type policyS3Keys struct{}

func (policyS3Keys) Create(_ context.Context, request s3keys.CreateRequest) (string, *s3keys.Key, error) {
	return "secret", &s3keys.Key{ID: "s3k_policy", ProjectID: request.ProjectID, Buckets: []string{}}, nil
}

func (policyS3Keys) List(context.Context, string) ([]*s3keys.Key, error) { return []*s3keys.Key{}, nil }

func (policyS3Keys) Revoke(_ context.Context, projectID, id string) (*s3keys.Key, error) {
	return &s3keys.Key{ID: id, ProjectID: projectID}, nil
}

// policyDeployTokens resolves the one deploy token the matrix holds.
type policyDeployTokens struct{}

func (policyDeployTokens) ResolveDeployToken(_ context.Context, raw string) (*sites.DeployToken, error) {
	if raw != policyDeployToken {
		return nil, nil
	}
	return &sites.DeployToken{ID: "policy-token", SiteID: "x", ProjectID: matrixProjectA, Name: "ci", CreatedBy: matrixDevID}, nil
}

func (policyDeployTokens) RecordDeployTokenUse(context.Context, *sites.DeployToken) {}

// policyTokenStore completes fakestore.Tokens into a storage.TokenStore so the
// token routes resolve ownership for real instead of panicking.
type policyTokenStore struct{ *fakestore.Tokens }

func (s *policyTokenStore) CreateToken(_ context.Context, t *domain.AccessToken) error {
	s.ByHash[t.TokenHash] = t
	return nil
}

func (s *policyTokenStore) ListTokensByUser(_ context.Context, userID string) ([]*domain.AccessToken, error) {
	out := []*domain.AccessToken{}
	for _, t := range s.ByHash {
		if t.UserID == userID {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *policyTokenStore) DeleteToken(_ context.Context, hash string) error {
	delete(s.ByHash, hash)
	return nil
}

func (s *policyTokenStore) UpdateTokenExpiry(context.Context, string, *time.Time) error { return nil }
func (s *policyTokenStore) TouchTokenLastUsed(context.Context, string, time.Time) error { return nil }

// mountedRoutes returns every method + pattern the router registers.
func mountedRoutes(t *testing.T, router http.Handler) []routepolicy.Key {
	t.Helper()
	mux, ok := router.(*chi.Mux)
	if !ok {
		t.Fatal("buildRouter must return a *chi.Mux")
	}
	var keys []routepolicy.Key
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		keys = append(keys, routepolicy.Key{Method: method, Pattern: pattern})
		return nil
	}
	if err := chi.Walk(mux, walk); err != nil {
		t.Fatalf("walk router: %v", err)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	return keys
}

// TestEveryMountedRouteHasAPolicyRow is the guard: a route mounted without a
// row fails here, and a row left behind by a deleted route fails here too.
func TestEveryMountedRouteHasAPolicyRow(t *testing.T) {
	harness, _ := policyRouter(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatalf("route policy table: %v", err)
	}
	matched := map[routepolicy.Key]bool{}
	for _, key := range mountedRoutes(t, harness.router) {
		if _, ok := index[key]; !ok {
			t.Errorf("mounted route %s has no row in internal/routepolicy — declare who may call it", key)
			continue
		}
		matched[key] = true
	}
	for key := range index {
		if !matched[key] {
			t.Errorf("route policy declares %s, which the router does not mount — the row is stale", key)
		}
	}
}

// concreteRequestPath turns a chi pattern into a request path aimed at the
// org-A tenant, so the project and org params name resources the synthetic
// members really belong to.
func concreteRequestPath(pattern string) string {
	path := strings.ReplaceAll(pattern, "{"+routepolicy.ParamProject+"}", matrixProjectA)
	path = strings.ReplaceAll(path, "{"+routepolicy.ParamOrg+"}", matrixOrgA)
	path = strings.ReplaceAll(path, "*", "x")
	for strings.Contains(path, "{") {
		start, end := strings.Index(path, "{"), strings.Index(path, "}")
		path = path[:start] + "x" + path[end+1:]
	}
	return path
}

// TestRoutePolicyMatrix drives the real router with every principal on every
// row and asserts the allow/deny outcome the row implies.
func TestRoutePolicyMatrix(t *testing.T) {
	harness, principals := policyRouter(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatalf("route policy table: %v", err)
	}
	for key, row := range index {
		path := concreteRequestPath(key.Pattern)
		for _, p := range principals {
			want := routepolicy.Expect(row, key.Method, p.Principal)
			if want == routepolicy.Unasserted {
				continue
			}
			t.Run(key.String()+"/"+p.Name, func(t *testing.T) {
				code, body := harness.request(key.Method, path, p.token)
				assertOutcome(t, want, code, body)
			})
		}
	}
}

func assertOutcome(t *testing.T, want routepolicy.Expectation, code int, body string) {
	t.Helper()
	if want == routepolicy.Allow {
		if isGateRefusal(body) {
			t.Fatalf("gate refused with %d (%s); the row says this caller may reach the handler", code, strings.TrimSpace(body))
		}
		return
	}
	if code != expectedStatus(want) {
		t.Fatalf("got %d (%s), want %d", code, strings.TrimSpace(body), expectedStatus(want))
	}
	if !isGateRefusal(body) {
		t.Fatalf("got the right status %d but body %q is not a gate refusal — the handler answered, the gate did not", code, strings.TrimSpace(body))
	}
}

func expectedStatus(want routepolicy.Expectation) int {
	switch want {
	case routepolicy.Deny401:
		return http.StatusUnauthorized
	case routepolicy.Deny403:
		return http.StatusForbidden
	default:
		return http.StatusNotFound
	}
}

// TestCrossTenantProjectParam covers the second tenant dimension: for every
// route naming a {projectId}, a caller with full authority in org A must not
// reach org B's project — whether or not the route runs RequireProjectAccess.
func TestCrossTenantProjectParam(t *testing.T) {
	harness, principals := policyRouter(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatalf("route policy table: %v", err)
	}
	owner := principalNamed(t, principals, "orgOwner")
	checked := 0
	for key, row := range index {
		if !strings.Contains(key.Pattern, "{"+routepolicy.ParamProject+"}") || row.Auth != routepolicy.AuthSession {
			continue
		}
		if key.Method == http.MethodOptions {
			// The CORS middleware answers every preflight at the root, above
			// routing — no tenant is resolved and nothing is disclosed.
			continue
		}
		if row.Permission != "" {
			// A platform-permission route refuses a tenant before it reads the
			// project id at all, so 403 is its answer and it confirms nothing.
			t.Logf("%s is platform-permission gated; a tenant is refused 403 before the project id is read", key)
			continue
		}
		checked++
		path := strings.ReplaceAll(concreteRequestPath(key.Pattern), matrixProjectA, matrixProjectB)
		t.Run(key.String(), func(t *testing.T) {
			code, body := harness.request(key.Method, path, owner.token)
			if code != http.StatusNotFound || !isGateRefusal(body) {
				t.Fatalf("org-A owner reached org-B's project: got %d (%s), want 404", code, strings.TrimSpace(body))
			}
		})
	}
	if checked == 0 {
		t.Fatal("no project-scoped rows were checked; the table or the walk lost them")
	}
}

func principalNamed(t *testing.T, principals []principal, name string) principal {
	t.Helper()
	for _, p := range principals {
		if p.Name == name {
			return p
		}
	}
	t.Fatalf("principal %q is not in the matrix", name)
	return principal{}
}

// EXC-418: /api/setup/status takes no credential, so the only thing standing
// between it and an unbounded request loop is the per-IP limiter. It is
// mounted here because the route is anonymous, not despite it.
func TestSetupStatusIsRateLimited(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.rlStatus = custommw.RateLimit(custommw.PerIP, 2, time.Minute)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)

	codes := make([]int, 0, 4)
	for i := 0; i < 4; i++ {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/setup/status", nil))
		codes = append(codes, w.Code)
	}
	if codes[len(codes)-1] != http.StatusTooManyRequests {
		t.Fatalf("four anonymous polls answered %v; the last must be refused", codes)
	}
}

// Polling the status reads must not spend the budget of login, register and sign-in:
// a Studio that loads a page cannot lock its own user out of signing in, and a client
// that hammers login cannot make Studio's first-run check fail.
func TestStatusReadsKeepToTheirOwnBucket(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.rlUnauth = custommw.RateLimit(custommw.PerIP, 1, time.Minute)
	deps.rlStatus = custommw.RateLimit(custommw.PerIP, 1_000, time.Minute)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)

	login := func() int {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"nobody@example.test","password":"x"}`)))
		return w.Code
	}
	login()
	if got := login(); got != http.StatusTooManyRequests {
		t.Fatalf("the second login answered %d; the credential budget of 1 must refuse it", got)
	}
	for _, path := range []string{"/api/auth/setup-status", "/api/setup/status"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("GET %s answered 429 after the credential budget was spent: it shares that bucket", path)
		}
	}
}

// The status reads are still limited, by their own budget.
func TestStatusReadsAreStillLimitedOnTheirOwn(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	deps.rlStatus = custommw.RateLimit(custommw.PerIP, 2, time.Minute)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	last := 0
	for i := 0; i < 4; i++ {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/auth/setup-status", nil))
		last = w.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("four setup-status reads answered %d at the end; the status bucket must refuse past its budget", last)
	}
}

// The credential routes stay on the strict credential bucket, whatever the status bucket allows.
func TestCredentialRoutesStayOnTheCredentialBucket(t *testing.T) {
	for _, route := range []string{"/api/auth/register", "/api/auth/login", "/api/auth/login/mfa"} {
		t.Run(route, func(t *testing.T) {
			instances := fakestore.NewInstances()
			platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
			deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
			deps.rlUnauth = custommw.RateLimit(custommw.PerIP, 1, time.Minute)
			deps.rlStatus = custommw.RateLimit(custommw.PerIP, 1_000, time.Minute)
			router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
			post := func() int {
				w := httptest.NewRecorder()
				router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"username":"nobody@example.test","password":"x"}`)))
				return w.Code
			}
			post()
			if got := post(); got != http.StatusTooManyRequests {
				t.Fatalf("the second POST %s answered %d; it must spend the credential budget of 1", route, got)
			}
		})
	}
}

// EXC-418: the verification send used the general authenticated limiter, 600 a
// minute — enough for one caller to mail themselves into a blocked sending
// domain. It carries its own, far smaller budget.
func TestVerificationSendHasItsOwnSmallBudget(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	principals := policyPrincipals(platform)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	caller := principalNamed(t, principals, "orgDeveloper")

	send := func() int {
		req := httptest.NewRequest(http.MethodPost, "/api/email/verify/send", nil)
		req.Header.Set("Authorization", "Bearer "+caller.token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	// The general authenticated limiter allows 600 a minute, so a budget that
	// refuses well before that is the one under test.
	refusedAt := 0
	for i := 1; i <= 60 && refusedAt == 0; i++ {
		if send() == http.StatusTooManyRequests {
			refusedAt = i
		}
	}
	if refusedAt == 0 {
		t.Fatal("60 sends by one caller were all accepted")
	}
}

// EXC-536: minting a personal access token carries its own small budget, so a
// stolen session cannot mint credentials in bulk; listing is not charged.
func TestTokenCreationHasItsOwnSmallBudget(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	principals := policyPrincipals(platform)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	caller := principalNamed(t, principals, "orgDeveloper")

	call := func(method string) int {
		req := httptest.NewRequest(method, "/api/auth/tokens/", strings.NewReader(`{"name":"bulk","scopes":["read"]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+caller.token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	refusedAt := 0
	for i := 1; i <= tokenCreateBudget+1 && refusedAt == 0; i++ {
		if code := call(http.MethodPost); code == http.StatusTooManyRequests {
			refusedAt = i
		} else if code != http.StatusCreated {
			t.Fatalf("mint %d answered %d", i, code)
		}
	}
	if refusedAt != tokenCreateBudget+1 {
		t.Fatalf("the mint past the budget of %d must be refused, refused at %d", tokenCreateBudget, refusedAt)
	}
	if code := call(http.MethodGet); code != http.StatusOK {
		t.Fatalf("listing must not share the mint budget, got %d", code)
	}
}

// EXC-553: creating an organization carries its own small budget, counted on
// every attempt, refused or not; listing is not charged.
func TestOrgCreationHasItsOwnSmallBudget(t *testing.T) {
	instances := fakestore.NewInstances()
	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	deps := policyDeps(t, instances, platform, edgefn.NewFunctionStore(t.TempDir()))
	principals := policyPrincipals(platform)
	router := buildRouter(config.AppConfig{DeploymentMode: "cloud"}, platform, instances, deps)
	caller := principalNamed(t, principals, "orgDeveloper")

	call := func(method string, attempt int) int {
		body := fmt.Sprintf(`{"name":"Org %d","slug":"org-%d"}`, attempt, attempt)
		req := httptest.NewRequest(method, "/api/orgs/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+caller.token)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code
	}
	refusedAt := 0
	for i := 1; i <= orgCreateBudget+1 && refusedAt == 0; i++ {
		if code := call(http.MethodPost, i); code == http.StatusTooManyRequests {
			refusedAt = i
		} else if code != http.StatusCreated && code != http.StatusConflict {
			t.Fatalf("create %d answered %d", i, code)
		}
	}
	if refusedAt != orgCreateBudget+1 {
		t.Fatalf("the create past the budget of %d must be refused, refused at %d", orgCreateBudget, refusedAt)
	}
	if code := call(http.MethodGet, 0); code != http.StatusOK {
		t.Fatalf("listing must not share the create budget, got %d", code)
	}
}
