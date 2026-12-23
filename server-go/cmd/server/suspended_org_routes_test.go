package main

import (
	"context"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/go-chi/chi/v5"
)

// EXC-845: writes outside a project mount must be decided too. A route that
// names an org is gated like a project write; any other write must be listed
// below with the reason it needs no gate, so a new route fails here until
// someone decides.

var orgScopedPrefix = "/api/orgs/{orgId}"

// notOrgScoped are the writes that need no suspended-org gate, each with why.
var notOrgScoped = map[string]string{
	"POST /api/help/ask": "a question to the help assistant (EXC-1190); no org, sends public docs only, and a suspended account is refused on every request",
	"PUT /storage/v1/object/upload/{projectId}/{bucket}/{uploadId}": "a file link carries its own token and sits behind RequireServableProject like the public reads, which refuses a suspended org (TestFileLinksAreRefusedForASuspendedOrg)",
	"POST /api/credits/terms":                          "the caller's own acceptance of the credit terms; no org, and a suspended account is refused on every request",
	"POST /api/auth/login":                             "no org in the request; a suspended account is refused at login",
	"POST /api/auth/login/mfa":                         "second sign-in step; no org, and a suspended account is refused when the session would open",
	"POST /api/auth/mfa/enroll":                        "the caller's own two-step set-up; no org",
	"POST /api/auth/mfa/enroll/confirm":                "the caller's own two-step set-up; no org",
	"POST /api/auth/mfa/recovery-codes":                "replaces the caller's own recovery codes (EXC-990); no org",
	"DELETE /api/auth/sessions/{sessionId}":            "ends one of the caller's own sessions (EXC-990); no org",
	"POST /api/auth/sessions/revoke-others":            "ends the caller's own other sessions (EXC-990); no org",
	"POST /api/auth/mfa/disable":                       "the caller's own two-step set-up; no org",
	"POST /api/auth/users/{userId}/mfa/reset":          "platform admin only; names an account, no org",
	"POST /api/auth/logout":                            "ends the caller's own session",
	"POST /api/auth/register":                          "creates an account, no org",
	"POST /api/auth/tokens/":                           "the caller's own credential; a suspended account is refused on every request",
	"DELETE /api/auth/tokens/{tokenHash}":              "revokes the caller's own credential",
	"POST /api/auth/tokens/{tokenHash}/rotate":         "the caller's own credential",
	"POST /api/auth/tokens/{tokenHash}/expire":         "ends the caller's own credential sooner",
	"POST /api/auth/ssh-keys/challenge":                "issues a challenge for the caller's own SSH key (EXC-966); no org, and a suspended account is refused on every request",
	"POST /api/auth/ssh-keys/":                         "adds the caller's own SSH key (EXC-966); no org, and a suspended account is refused on every request",
	"POST /api/auth/ssh-keys/confirm":                  "activates the caller's own pending SSH key (EXC-966); no org, and a suspended account is refused on every request",
	"DELETE /api/auth/ssh-keys/{keyId}":                "revokes the caller's own SSH key (EXC-966); no org, and a suspended account is refused on every request",
	"POST /api/auth/account/delete":                    "deletes the caller's own account (EXC-989); a shared org blocks it and a suspended account is refused",
	"POST /api/auth/account/delete/confirm":            "the mailed confirmation of the caller's own deletion (EXC-989); a suspended account is refused",
	"POST /api/auth/account/delete/cancel":             "token-bearing cancel of a deletion (EXC-989); the store refuses a suspended account",
	"POST /api/auth/account/delete/now":                "token-bearing delete now of a deletion (EXC-1111c); open to a suspended holder by owner decision (EXC-1134)",
	"POST /api/auth/users/":                            "platform admin creates a user",
	"DELETE /api/auth/users/{userId}":                  "platform admin only",
	"POST /api/auth/users/{userId}/verify-email":       "platform admin only",
	"POST /api/email/reset/confirm":                    "own account, no org",
	"POST /api/email/reset/check":                      "own account, no org",
	"POST /api/auth/password":                          "the caller's own password (EXC-988); no org, and a suspended account is refused on every request",
	"POST /api/auth/email-change":                      "the caller's own change of address (EXC-988); no org, and a suspended account is refused on every request",
	"DELETE /api/auth/email-change":                    "drops the caller's own change of address (EXC-988); no org",
	"POST /api/auth/email-change/confirm":              "confirms the caller's own change of address (EXC-988); no org, and a suspended account is refused on every request",
	"POST /api/auth/email-change/revert":               "the undo link mailed to an account's old address (EXC-988); no org, and the token is the credential",
	"POST /api/email/reset/send":                       "own account, no org",
	"POST /api/email/verify/confirm":                   "own account, no org",
	"POST /api/email/verify/resend":                    "own account, no org",
	"POST /api/email/verify/send":                      "own account, no org",
	"POST /api/orgs/invites/accept":                    "refused in the handler for a suspended org (org_invite_org_suspended_test)",
	"POST /api/provision/":                             "refused in the service for a suspended org (provisioning guard)",
	"POST /api/projects":                               "refused in the handler for a suspended org (TestSuspendedOrgCannotCreateProject)",
	"POST /api/provision/estimate":                     "computes a price, starts nothing",
	"POST /api/sites/github/webhook":                   "signed webhook; the builds it queues are guarded at queue and run time",
	"POST /internal/log-forwarder/ack":                 "service identity, internal listener",
	"POST /internal/log-forwarder/pull":                "service identity, internal listener",
	"POST /internal/waker/routes":                      "the waker's service account, internal listener",
	"POST /internal/waker/wake":                        "the waker's service account, internal listener; the pool wakes ACTIVE projects only",
	"POST /internal/registry/token":                    "service identity, internal listener",
	"POST /internal/ssh/authorize":                     "SSH bastion's service identity, internal listener; the open is refused for a suspended org inside the authorizer (orgSuspended)",
	"POST /internal/ssh/recheck":                       "SSH bastion's service identity, internal listener; a suspended org's tunnels are closed by the same authorizer",
	"GET /internal/ssh/events":                         "SSH bastion's service identity, internal listener; a read of closures already decided, starts nothing",
	"POST /internal/ssh/report":                        "SSH bastion's service identity, internal listener; records closes and failed logins, starts nothing",
	"GET /internal/ssh/keys":                           "SSH bastion's service identity, internal listener; a read of public key fingerprints, starts nothing",
	"POST /internal/runtime/functions/{fnId}/metadata": "function runtime callback",
	"POST /mcp":                           "dispatches into this router as the caller; every tool meets these gates",
	"POST /metrics":                       "scrape endpoint",
	"PUT /api/parameter-groups/{name}":    "platform-wide configuration, platform admin only",
	"POST /api/parameter-groups/":         "platform-wide configuration, platform admin only",
	"DELETE /api/parameter-groups/{name}": "platform-wide configuration, platform admin only",
}

func writeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

func exemptByPrefix(pattern string) bool {
	if pattern == "/mcp" || pattern == "/metrics" {
		return true // /mcp dispatches into this router as the caller; /metrics is a scrape
	}
	for _, prefix := range []string{"/api/admin/", "/functions/v1/", "/internal/storage/", "/internal/invoke/", "/internal/runtime/projects/"} {
		if strings.HasPrefix(pattern, prefix) {
			return true
		}
	}
	return false
}

func orgConcretePath(pattern string) string {
	return concretePath(strings.ReplaceAll(pattern, "{orgId}", matrixOrgA))
}

func TestEveryOrgWriteIsGatedOrDecided(t *testing.T) {
	suspended, who := suspendedMatrixWho(t, true)
	unsuspended, _ := suspendedMatrixWho(t, false)
	orgWrites := 0
	walk := func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !writeMethod(method) || exemptByPrefix(pattern) {
			return nil
		}
		key := method + " " + pattern
		switch {
		case strings.HasPrefix(pattern, orgScopedPrefix):
			orgWrites++
			checkOrgWrite(t, suspended, unsuspended, who, method, pattern)
		case strings.Contains(pattern, "{projectId}") && !isPublicProjectRoute(pattern):
		case notOrgScoped[key] != "":
		default:
			t.Errorf("%s has no suspended-org gate and no entry in notOrgScoped: decide, then gate it or list it with the reason", key)
		}
		return nil
	}
	if err := chi.Walk(suspended, walk); err != nil {
		t.Fatal(err)
	}
	if orgWrites < 6 {
		t.Fatalf("walked only %d org writes; the router lost mounts", orgWrites)
	}
}

func checkOrgWrite(t *testing.T, suspended, unsuspended http.Handler, who callers, method, pattern string) {
	t.Helper()
	token := who[callerDeveloper]
	if method == http.MethodDelete && strings.Contains(pattern, "/members/") {
		token = who[callerOrgAdmin]
	}
	path := orgConcretePath(pattern)
	code, body := suspendedRequest(suspended, method, path, token)
	refused := code == http.StatusForbidden && strings.Contains(body, orgguard.Message)
	switch {
	case suspendedMayWrite(method, path) && refused:
		t.Errorf("%s %s: refused a write the suspended may make", method, pattern)
	case !suspendedMayWrite(method, path) && !refused:
		t.Errorf("%s %s: got %d %q for a suspended owner's org, want 403 %q", method, pattern, code, body, orgguard.Message)
	}
	if code, body := suspendedRequest(unsuspended, method, path, token); strings.Contains(body, orgguard.Message) {
		t.Errorf("%s %s: refused an org in good standing: %d %q", method, pattern, code, body)
	}
}

func TestSuspendedOrgIsNotRevealedToANonMember(t *testing.T) {
	suspended, who := suspendedMatrixWho(t, true)
	code, body := suspendedRequest(suspended, http.MethodPatch, "/api/orgs/"+matrixOrgA+"/", who[callerOtherOrg])
	if code != http.StatusNotFound || strings.Contains(body, orgguard.Message) {
		t.Fatalf("a non-member got %d %q, want the plain 404", code, body)
	}
}

func TestSuspendedOrgIsNotRevealedToANonMemberOnProjectMembers(t *testing.T) {
	suspended, who := suspendedMatrixWho(t, true)
	base := "/api/orgs/" + matrixOrgA + "/projects/" + matrixProjectA + "/members/"
	for _, call := range []struct{ method, path string }{
		{http.MethodPost, base},
		{http.MethodPatch, base + "x"},
		{http.MethodDelete, base + "x"},
	} {
		code, body := suspendedRequest(suspended, call.method, call.path, who[callerOtherOrg])
		if strings.Contains(body, orgguard.Message) {
			t.Errorf("%s %s: a non-member got %d %q, which reveals the suspension", call.method, call.path, code, body)
		}
	}
}

// goodStandingGuard is the production guard over a world with no suspension.
func goodStandingGuard(instances storage.InstanceStore) *orgguard.Guard {
	return orgguard.New(instances, func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil })
}

// File links are served only for a project the platform may serve (EXC-1076): an
// owner that is suspended gets the uniform 404 on every link route, before the
// token is read, and an owner in good standing reaches the handler.
func TestFileLinksAreRefusedForASuspendedOrg(t *testing.T) {
	suspended, _ := suspendedMatrixWho(t, true)
	active, _ := suspendedMatrixWho(t, false)
	for _, req := range []struct{ method, path string }{
		{http.MethodGet, "/storage/v1/object/sign/" + matrixProjectA + "/media/a.png?exp=1&sig=x"},
		{http.MethodHead, "/storage/v1/object/sign/" + matrixProjectA + "/media/a.png?exp=1&sig=x"},
		{http.MethodPut, "/storage/v1/object/upload/" + matrixProjectA + "/media/upl_1?exp=1&sig=x&size=1&type=text%2Fplain"},
		{http.MethodGet, "/storage/v1/object/public/" + matrixProjectA + "/media/a.png"},
	} {
		// An upload that does not match its link is refused before the project is read (EXC-1209), so this one does.
		ask := func() *http.Request {
			if req.method != http.MethodPut {
				return httptest.NewRequest(req.method, req.path, nil)
			}
			upload := httptest.NewRequest(req.method, req.path, strings.NewReader("x"))
			upload.Header.Set("Content-Type", "text/plain")
			return upload
		}
		blocked := httptest.NewRecorder()
		suspended.ServeHTTP(blocked, ask())
		if blocked.Code != http.StatusNotFound {
			t.Errorf("%s %s: a suspended org's link answered %d, want the uniform 404", req.method, req.path, blocked.Code)
		}
		// The same answer as for a project nobody has, byte for byte: any other text would name the project.
		nobody := httptest.NewRecorder()
		unknown := ask()
		unknown.URL.Path = strings.Replace(unknown.URL.Path, matrixProjectA, "proj-nobodyhere", 1)
		suspended.ServeHTTP(nobody, unknown)
		if nobody.Code != blocked.Code || nobody.Body.String() != blocked.Body.String() {
			t.Errorf("%s %s: suspended answered %d %q, an unknown project %d %q", req.method, req.path,
				blocked.Code, blocked.Body.String(), nobody.Code, nobody.Body.String())
		}
		reached := httptest.NewRecorder()
		active.ServeHTTP(reached, ask())
		if reached.Code == http.StatusNotFound && reached.Body.String() == blocked.Body.String() {
			t.Errorf("%s %s: the gate answered an org in good standing as it does a suspended one", req.method, req.path)
		}
	}
}
