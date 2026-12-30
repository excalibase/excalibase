package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// EXC-365: the capability table in internal/middleware/capability.go is a
// hand-maintained allowlist. Nothing in the build compares it against what the
// platform's own services actually call, so a route added later — the
// permission document (EXC-370), the vault credential read, the mail relay — silently answers 403
// to the service that needs it and the failure only surfaces in an e2e run.
//
// This file is that comparison: the inventory below is every control-plane
// endpoint each service calls, driven against the REAL router built by
// buildRouter with the principal's real chart permission list.
//
// Sources of the inventory:
//   engine   excalibase-graphql   the EXC-370 permission document,
//            ProvisioningProjectCorsProvider
//            (project info), VaultCredentialService (excalibase_app creds)
//   auth     excalibase-auth      cmd/server/main.go (signing key),
//            internal/pool/manager.go (auth_admin creds, project info)
//   watcher  excalibase-watcher   makes no control-plane HTTP call at all

// chartPermissions is the permission list each service principal is minted
// with. It must stay identical to serviceTokens.<service>.permissions in
// excalibase-service charts/platform-aio/values.yaml — the bootstrap Job
// passes those verbatim to the token-minting endpoint (svc-auth's provider
// secret read is appended there only with features.authOAuth, the guest
// Turnstile secret read only with features.authGuest, the auth hook signing
// secret read only with features.authHooks, the MFA key read only with
// features.authMfa). This is the only copy
// in the package; the other cmd/server authz tests read it from here.
var chartPermissions = map[string][]string{
	svcAuth: {
		"vault:read:pki/signing/*",
		"vault:read:projects/*/credentials/auth_admin",
		"vault:read:projects/*/auth/providers/*",
		"vault:read:projects/*/auth/captcha",
		"vault:read:projects/*/auth/hooks",
		"vault:read:projects/*/auth/mfa",
		"projects:info:read",
		"email:send",
		"sessions:end",
	},
	svcGraphql: {
		"vault:read:projects/*/credentials/excalibase_app",
		"projects:info:read",
		"policies:read",
		"projects:wake",
	},
	// svc-bootstrap: platform-aio.bootstrapPermissions with the plaintext
	// unseal provider, the widest list the chart gives it.
	svcBootstrap: {
		"service-tokens:manage:svc-auth",
		"service-tokens:manage:svc-graphql",
		"vault:init",
		"vault:unseal",
	},
}

const (
	svcAuth      = "svcAuth"
	svcGraphql   = "svcGraphql"
	svcBootstrap = "svcBootstrap"

	contractProject = "proj-a"
	// contractProviderSecretPath is where the auth service reads a project's
	// OAuth client secret (EXC-662).
	contractProviderSecretPath = "/api/vault/secrets/projects/" + contractProject + "/auth/providers/github"
	contractProviderSecret     = "contract-client-secret"
	// contractCaptchaSecretPath is where it reads the guest Turnstile secret.
	contractCaptchaSecretPath = "/api/vault/secrets/projects/" + contractProject + "/auth/captcha"
	contractCaptchaSecret     = "contract-turnstile-secret"
	// contractHooksSecretPath is where it reads the auth hook signing secret.
	contractHooksSecretPath = "/api/vault/secrets/projects/" + contractProject + "/auth/hooks"
	contractHooksSecret     = "contract-hook-secret"
	// contractMFAKeyPath is where it reads the key that seals TOTP secrets.
	contractMFAKeyPath = "/api/vault/secrets/projects/" + contractProject + "/auth/mfa"
	svcAuthUserID      = "svc-auth-1"
	svcGraphqlUser     = "svc-graphql-1"
)

// serviceCall is one control-plane endpoint a service principal depends on.
type serviceCall struct {
	caller, method, path, capability, source string
}

// platformCalls is the complete inventory: every request the platform's own
// services make, with the capability RequiredCapability demands for it.
var platformCalls = []serviceCall{
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/permissions/", "policies:read", "engine permission document (EXC-370)"},
	{svcGraphql, http.MethodGet, "/api/projects/proj-a/info", "projects:info:read", "engine ProvisioningProjectCorsProvider"},
	{svcGraphql, http.MethodGet, "/api/vault/secrets/projects/proj-a/credentials/excalibase_app", "vault:read:projects/proj-a/credentials/excalibase_app", "engine VaultCredentialService"},
	{svcGraphql, http.MethodPost, "/api/provision/proj-a/wake", "projects:wake", "engine ProjectWakeService (a sleeping serverless database)"},
	{svcGraphql, http.MethodGet, "/api/revoked-api-keys", "projects:info:read", "engine RevokedKeys (EXC-1221)"},

	{svcAuth, http.MethodGet, "/api/vault/secrets/pki/signing/private", "vault:read:pki/signing/private", "auth cmd/server fetchSigningKey"},
	{svcAuth, http.MethodGet, "/api/vault/secrets/projects/proj-a/credentials/auth_admin", "vault:read:projects/proj-a/credentials/auth_admin", "auth pool.Manager fetchCredentials"},
	{svcAuth, http.MethodGet, "/api/projects/proj-a/info", "projects:info:read", "auth pool.Manager GetProjectInfo"},
	{svcAuth, http.MethodGet, contractProviderSecretPath, "vault:read:projects/proj-a/auth/providers/github", "auth OAuth client secret (EXC-662)"},
	{svcAuth, http.MethodGet, contractCaptchaSecretPath, "vault:read:projects/proj-a/auth/captcha", "auth guest Turnstile secret (EXC-662)"},
	{svcAuth, http.MethodGet, contractHooksSecretPath, "vault:read:projects/proj-a/auth/hooks", "auth hook signing secret (EXC-662)"},
	{svcAuth, http.MethodGet, contractMFAKeyPath, "vault:read:projects/proj-a/auth/mfa", "auth MFA key (EXC-662)"},
	{svcAuth, http.MethodPost, "/internal/email/send", "email:send", "auth mail relay"},
	{svcAuth, http.MethodPost, "/api/ended-sessions", "sessions:end", "auth ends app sign-ins (EXC-1325)"},

	// Every capability token may read its own identity.
	{svcAuth, http.MethodGet, "/api/auth/me", "self:read", "service credential self-check"},
	{svcGraphql, http.MethodGet, "/api/auth/me", "self:read", "service credential self-check"},
}

// forbiddenCalls are requests each principal must NOT reach: another service's
// secrets, any write to the permission surface, and the platform's own
// administrative doors.
var forbiddenCalls = []serviceCall{
	{svcGraphql, http.MethodGet, "/api/vault/secrets/projects/proj-a/credentials/auth_admin", "", "the auth service's role"},
	{svcGraphql, http.MethodGet, "/api/vault/secrets/projects/proj-a/credentials/admin", "", "the project owner's role"},
	{svcGraphql, http.MethodGet, "/api/vault/secrets/pki/signing/private", "", "the platform signing key"},
	{svcGraphql, http.MethodGet, contractProviderSecretPath, "", "a project's OAuth client secret"},
	{svcGraphql, http.MethodGet, contractCaptchaSecretPath, "", "a project's Turnstile secret"},
	{svcGraphql, http.MethodGet, contractHooksSecretPath, "", "a project's hook signing secret"},
	{svcGraphql, http.MethodGet, contractMFAKeyPath, "", "a project's MFA key"},
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/rls-policies/", "", "the removed row-policy store"},
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/column-policies/", "", "the removed column-policy store"},
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/table-grants/", "", "the removed table-grant store"},
	{svcGraphql, http.MethodPut, "/api/provision/proj-a/permissions/tables/public.orders/roles/user/select", "", "writing a permission"},
	{svcGraphql, http.MethodDelete, "/api/provision/proj-a/permissions/tables/public.orders/roles/user/select", "", "deleting a permission"},
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/permissions/tables/public.orders/roles/user/select", "", "anything below the document"},
	{svcGraphql, http.MethodPost, "/api/provision/proj-a/tracked-functions/", "", "tracking a function"},
	{svcGraphql, http.MethodDelete, "/api/provision/proj-a/tracked-functions/public.search_orders", "", "untracking a function"},
	{svcGraphql, http.MethodPut, "/api/provision/proj-a/function-permissions/public.search_orders/roles/user", "", "granting a function"},
	{svcGraphql, http.MethodDelete, "/api/provision/proj-a/function-permissions/public.search_orders/roles/user", "", "revoking a function"},
	{svcGraphql, http.MethodPost, "/internal/email/send", "", "sending platform mail"},
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/credentials", "", "the project's own credentials"},
	{svcGraphql, http.MethodGet, "/api/provision/proj-a/wake", "", "reading the wake route"},
	{svcGraphql, http.MethodPut, "/api/provision/proj-a/serverless", "", "turning serverless on or off"},
	{svcAuth, http.MethodPost, "/api/provision/proj-a/wake", "", "waking a database is the engine's, not the auth service's"},

	{svcAuth, http.MethodGet, "/api/vault/secrets/projects/proj-a/credentials/excalibase_app", "", "the engine's role"},
	{svcAuth, http.MethodGet, contractHooksSecretPath + "/extra", "", "anything below the hook secret"},
	{svcAuth, http.MethodGet, "/api/vault/secrets/projects/proj-a/credentials/admin", "", "the project owner's role"},
	{svcAuth, http.MethodGet, "/api/provision/proj-a/permissions/", "", "the permission document"},
	{svcAuth, http.MethodPost, "/api/auth/tokens", "", "minting further tokens"},
	{svcGraphql, http.MethodPost, "/api/ended-sessions", "", "ending sign-ins is the auth service's, not the engine's"},
	{svcAuth, http.MethodGet, "/api/admin/projects", "", "the platform admin surface"},
}

// contractRouter builds the production router with every dependency the
// inventory touches wired — vault seeded, permission store, mail relay — and
// returns the raw bearer token of each service principal.
func contractRouter(t *testing.T) (http.Handler, callers) {
	return contractRouterWithProjectStatus(t, "ACTIVE")
}

// contractRouterWithProjectStatus is contractRouter with the contract
// project in a chosen lifecycle state.
func contractRouterWithProjectStatus(t *testing.T, status string) (http.Handler, callers) {
	return contractRouterWith(t, status, chartPermissions)
}

// contractRouterWithTokens is contractRouter with the given principals minted with other permission lists:
// the lists an install carried before the chart changed them.
func contractRouterWithTokens(t *testing.T, minted map[string][]string) (http.Handler, callers) {
	t.Helper()
	lists := map[string][]string{}
	for name, permissions := range chartPermissions {
		lists[name] = permissions
	}
	for name, permissions := range minted {
		lists[name] = permissions
	}
	return contractRouterWith(t, "ACTIVE", lists)
}

func contractRouterWith(t *testing.T, status string, lists map[string][]string, tweaks ...func(*handlerDeps)) (http.Handler, callers) {
	t.Helper()
	localVault, err := newLocalVault(vault.NewMemoryStore(), true, filepath.Join(t.TempDir(), "unseal.key"), "")
	if err != nil {
		t.Fatalf("newLocalVault: %v", err)
	}
	t.Cleanup(func() { localVault.Close() })
	for _, secret := range []string{
		"pki/signing/private",
		"projects/" + contractProject + "/credentials/auth_admin",
		"projects/" + contractProject + "/credentials/excalibase_app",
		"projects/" + contractProject + "/credentials/admin",
	} {
		if err := localVault.Put(secret, map[string]string{"username": "u", "password": "p"}); err != nil {
			t.Fatalf("seed %s: %v", secret, err)
		}
	}

	if err := localVault.Put(domain.AuthProviderSecretPath(contractProject, domain.AuthProviderGitHub),
		map[string]string{"client_secret": contractProviderSecret}); err != nil {
		t.Fatalf("seed provider secret: %v", err)
	}
	if err := localVault.Put(domain.GuestCaptchaSecretPath(contractProject), map[string]string{"secret_key": contractCaptchaSecret}); err != nil {
		t.Fatalf("seed captcha secret: %v", err)
	}
	if err := localVault.Put(domain.AuthHooksSecretPath(contractProject), map[string]string{"secret": contractHooksSecret}); err != nil {
		t.Fatalf("seed hook secret: %v", err)
	}
	if err := localVault.Put(domain.MFAKeyPath(contractProject), map[string]string{domain.MFAKeyField: contractMFAKey}); err != nil {
		t.Fatalf("seed mfa key: %v", err)
	}
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: contractProject, OrgID: matrixOrgA, Status: status})

	platform := &fakePlatform{Orgs: fakestore.NewOrgs(), Tokens: fakestore.NewTokens()}
	platform.Users[svcAuthUserID] = &domain.User{ID: svcAuthUserID, Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	platform.Users[svcGraphqlUser] = &domain.User{ID: svcGraphqlUser, Role: "platform_admin", Active: true, Kind: domain.UserKindService}

	who := callers{}
	for name, userID := range map[string]string{svcAuth: svcAuthUserID, svcGraphql: svcGraphqlUser} {
		raw := testutil.FixtureToken(name)
		platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{
			Name: name, UserID: userID, TokenHash: auth.HashToken(raw), Permissions: lists[name],
		}
		who[name] = raw
	}

	deps := matrixDeps(t, instances)
	deps.vaultHandler = handler.NewVaultHandler(localVault)
	deps.vaultHandler.SetInstanceStore(instances)
	deps.internalEmail = handler.NewInternalEmailHandler(&countingSender{}).WithSignInMail(features.NewStatic(), relayProjects{})
	wake, err := handler.NewProjectWakeHandler(contractWaker{}, time.Second)
	if err != nil {
		t.Fatalf("NewProjectWakeHandler: %v", err)
	}
	deps.projectWakeHandler = wake
	for _, tweak := range tweaks {
		tweak(deps)
	}
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	return buildRouter(cfg, platform, instances, deps), who
}

func contractRequest(router http.Handler, call serviceCall, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(call.method, call.path, strings.NewReader(`{"to":"u@example.com","projectId":"proj-a","template":"verify_email"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	// Auth and graphql reach provisioning on its internal listener (PROVISIONING_URL, port 24005).
	custommw.MarkInternalListener(router).ServeHTTP(w, req)
	return w
}

// TestPlatformServiceCallsAreAuthorized is the contract: every request the
// platform's own services make must get past authentication and the
// capability gate. A route the capability table forgot answers 403 here
// instead of in an e2e run.
func TestPlatformServiceCallsAreAuthorized(t *testing.T) {
	router, who := contractRouter(t)
	for _, call := range platformCalls {
		t.Run(call.caller+" "+call.method+" "+call.path, func(t *testing.T) {
			w := contractRequest(router, call, who[call.caller])
			if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
				t.Fatalf("%s (%s) refused with %d: %s — needs capability %q",
					call.path, call.source, w.Code, w.Body.String(), call.capability)
			}
		})
	}
}

func TestPlatformServicesAreRefusedEverythingElse(t *testing.T) {
	router, who := contractRouter(t)
	for _, call := range forbiddenCalls {
		t.Run(call.caller+" "+call.method+" "+call.path, func(t *testing.T) {
			w := contractRequest(router, call, who[call.caller])
			if w.Code != http.StatusForbidden {
				t.Fatalf("%s (%s) got %d, want 403: %s", call.path, call.source, w.Code, w.Body.String())
			}
		})
	}
}

// A project the platform must not serve must not have its credentials handed
// to the engine or the auth service either — that is the door they actually
// use. 404, so a service treats the project as absent and stops serving it.
func TestServicesGetNoCredentialsForAProjectThatIsNotServable(t *testing.T) {
	for name, status := range map[string]string{
		"restoring": string(domain.StatusRestoring),
		"deleting":  string(domain.StatusDeleting),
	} {
		t.Run(name, func(t *testing.T) {
			router, who := contractRouterWithProjectStatus(t, status)
			for _, call := range []serviceCall{
				{svcGraphql, http.MethodGet, "/api/vault/secrets/projects/" + contractProject + "/credentials/excalibase_app", "", ""},
				{svcAuth, http.MethodGet, "/api/vault/secrets/projects/" + contractProject + "/credentials/auth_admin", "", ""},
			} {
				w := contractRequest(router, call, who[call.caller])
				if w.Code != http.StatusNotFound {
					t.Errorf("%s %s: got %d, want 404; body=%s", call.caller, call.path, w.Code, w.Body.String())
				}
			}
		})
	}
}

// EXC-370: the engine reads the permission document with policies:read; the
// document answers 404 for a project the platform does not know, so the
// engine refuses it instead of caching an empty set.
func TestEngineTokenReadsThePermissionDocument(t *testing.T) {
	router, who := contractRouter(t)
	for projectID, want := range map[string]int{contractProject: http.StatusOK, "proj-unknown": http.StatusNotFound} {
		call := serviceCall{caller: svcGraphql, method: http.MethodGet, path: "/api/provision/" + projectID + "/permissions/"}
		w := contractRequest(router, call, who[svcGraphql])
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", projectID, w.Code, want, w.Body.String())
		}
		if want == http.StatusOK && !strings.Contains(w.Body.String(), `"tables":[]`) {
			t.Fatalf("document body %s", w.Body.String())
		}
	}
}

// EXC-662: the auth service decodes exactly this object from the vault read.
func TestAuthServiceReadsTheProviderSecretAsAFlatObject(t *testing.T) {
	router, who := contractRouter(t)
	w := contractRequest(router, serviceCall{caller: svcAuth, method: http.MethodGet, path: contractProviderSecretPath}, who[svcAuth])
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body) != 1 || body["client_secret"] != contractProviderSecret {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// EXC-662: the auth service decodes {"secret_key"} from the guest captcha read.
func TestAuthServiceReadsTheCaptchaSecretAsAFlatObject(t *testing.T) {
	router, who := contractRouter(t)
	w := contractRequest(router, serviceCall{caller: svcAuth, method: http.MethodGet, path: contractCaptchaSecretPath}, who[svcAuth])
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body) != 1 || body["secret_key"] != contractCaptchaSecret {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// EXC-662: the auth service decodes {"secret"} from the hook secret read.
func TestAuthServiceReadsTheHookSecretAsAFlatObject(t *testing.T) {
	router, who := contractRouter(t)
	w := contractRequest(router, serviceCall{caller: svcAuth, method: http.MethodGet, path: contractHooksSecretPath}, who[svcAuth])
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body) != 1 || body["secret"] != contractHooksSecret {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// contractMFAKey is a fixture, base64 of 32 zero bytes.
const contractMFAKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

// EXC-662: the auth service decodes {"key"} from the MFA key read.
func TestAuthServiceReadsTheMFAKeyAsAFlatObject(t *testing.T) {
	router, who := contractRouter(t)
	w := contractRequest(router, serviceCall{caller: svcAuth, method: http.MethodGet, path: contractMFAKeyPath}, who[svcAuth])
	if w.Code != http.StatusOK {
		t.Fatalf("got %d", w.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body) != 1 || body["key"] != contractMFAKey {
		t.Fatalf("the body is not {\"key\"} with the stored key")
	}
}

// contractWaker wakes whatever it is asked for.
type contractWaker struct{}

func (contractWaker) WakeProject(context.Context, string) (string, error) {
	return "10.0.0.1:5432", nil
}

// The engine wakes a sleeping serverless database with projects:wake, and the answer
// names no address. A token minted before the chart granted the capability is
// refused: the engine then keeps answering as it did, never wakes the database.
func TestEngineTokenWakesASleepingDatabaseOnlyWithTheWakeCapability(t *testing.T) {
	router, who := contractRouter(t)
	call := serviceCall{caller: svcGraphql, method: http.MethodPost, path: "/api/provision/" + contractProject + "/wake"}
	w := contractRequest(router, call, who[svcGraphql])
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"awake"`) || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
	// Control: the same call with the list the chart minted before this capability.
	var withoutWake []string
	for _, permission := range chartPermissions[svcGraphql] {
		if permission != "projects:wake" {
			withoutWake = append(withoutWake, permission)
		}
	}
	router, who = contractRouterWithTokens(t, map[string][]string{svcGraphql: withoutWake})
	if refused := contractRequest(router, call, who[svcGraphql]); refused.Code != http.StatusForbidden {
		t.Fatalf("a token without projects:wake got %d: %s", refused.Code, refused.Body.String())
	}
}
