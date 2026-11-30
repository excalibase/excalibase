package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// EXC-730: the permanent security regression suite. Every walk here is
// enumerated from the REAL router, and each rule is stated beside the test, not
// read back from the route policy table: a table that encodes a bug would
// otherwise bless it (the routepolicy expectations once pinned the H1 bug).
// A new route is therefore decided here or the suite fails.

const (
	principalOtherOrg = "otherOrgMember"
	principalOwner    = "orgOwner"
	principalViewer   = "orgViewer"
	orgsPrefix        = "/api/orgs/"
	adminPrefix       = "/api/admin/"
	whySignIn         = "sign-in"
)

// regressionHarness is the policy harness plus a request that can carry
// headers and a raw target, so the attack tests can send what a client would.
type regressionHarness struct {
	*policyHarness
	principals []principal
}

func newRegressionHarness(t *testing.T) *regressionHarness {
	t.Helper()
	h, principals := policyRouter(t)
	return &regressionHarness{policyHarness: h, principals: principals}
}

func (h *regressionHarness) who(t *testing.T, name string) principal {
	t.Helper()
	return principalNamed(t, h.principals, name)
}

// send drives the router with a raw target and extra headers.
func (h *regressionHarness) send(method, target, token string, headers map[string]string) (int, string) {
	h.reseed()
	req := httptest.NewRequest(method, "http://control.test"+target, strings.NewReader(`{"projectId":"`+matrixProjectA+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, req)
	return recorder.Code, recorder.Body.String()
}

// routable is every mounted route a request can be aimed at; CORS preflight is
// answered above routing and names no tenant.
func (h *regressionHarness) routable(t *testing.T) []routepolicy.Key {
	t.Helper()
	var keys []routepolicy.Key
	for _, key := range mountedRoutes(t, h.router) {
		if key.Method != http.MethodOptions {
			keys = append(keys, key)
		}
	}
	if len(keys) < 300 {
		t.Fatalf("the walk found only %d routes; the router lost mounts", len(keys))
	}
	return keys
}

func hasParam(pattern, param string) bool { return strings.Contains(pattern, "{"+param+"}") }

func isWriteMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// refusedByGate is a refusal one of the authorization layers wrote.
func refusedByGate(code int, body string) bool {
	return code >= 400 && code < 500 && isGateRefusal(body)
}

// anonymousMayReach is the whole list of routes a caller with no credential
// may reach the handler of, decided once. Anything not listed must refuse.
var anonymousMayReach = map[string]string{
	"GET /api/auth/oauth/providers":                        "sign-in page",
	"GET /api/auth/oauth/{provider}/callback":              whySignIn,
	"GET /api/auth/oauth/{provider}/start":                 whySignIn,
	"GET /api/auth/setup-status":                           "first-run probe, names no tenant",
	"GET /api/config":                                      "public Studio config",
	"GET /api/setup/status":                                "first-run probe, rate limited",
	"GET /api/sites/github/callback":                       "GitHub app install redirect",
	"POST /api/sites/github/webhook":                       "signed webhook",
	"GET /api/vault/pki/public-key":                        "a public key",
	"GET /api/vault/status":                                "seal state only",
	"GET /healthz":                                         "liveness",
	"GET /readyz":                                          "readiness",
	"GET /storage/v1/object/public/{projectId}/{bucket}/*": "public bucket reads, gated by the bucket's public flag",
	"POST /api/auth/login":                                 whySignIn,
	"POST /api/auth/login/mfa":                             "second sign-in step",
	"POST /api/auth/logout":                                "ends the caller's own session",
	"POST /api/auth/register":                              "sign-up",
	"POST /api/email/reset/confirm":                        "token-bearing reset",
	"POST /api/email/reset/send":                           "reset mail, rate limited",
	"POST /api/email/verify/confirm":                       "token-bearing verification",
	"POST /api/email/verify/resend":                        "verification mail, rate limited",
}

// metricsMethods: /metrics is the scrape endpoint, mounted for every method.
var metricsMethods = []string{"DELETE", "GET", "HEAD", "PATCH", "POST", "PUT", "TRACE"}

func init() {
	for _, m := range metricsMethods {
		anonymousMayReach[m+" /metrics"] = "scrape endpoint"
	}
}

func TestAnonymousIsRefusedOnEveryRouteButTheListedPublicOnes(t *testing.T) {
	h := newRegressionHarness(t)
	seen := map[string]bool{}
	for _, key := range h.routable(t) {
		seen[key.String()] = true
		code, body := h.send(key.Method, concreteRequestPath(key.Pattern), "", nil)
		if _, listed := anonymousMayReach[key.String()]; listed {
			continue
		}
		if !refusedByGate(code, body) {
			t.Errorf("%s: anonymous got %d %.80q, want a gate refusal", key, code, body)
		}
	}
	for listed := range anonymousMayReach {
		if !seen[listed] {
			t.Errorf("anonymousMayReach lists %s, which the router no longer mounts", listed)
		}
	}
}

// viewerMayWrite is the whole list of writes an org viewer keeps on a tenant
// route, decided once.
var viewerMayWrite = map[string]string{}

func TestAViewerCannotWriteAnywhereInATenant(t *testing.T) {
	h := newRegressionHarness(t)
	viewer := h.who(t, principalViewer)
	checked := 0
	for _, key := range h.routable(t) {
		tenant := hasParam(key.Pattern, routepolicy.ParamProject) || hasParam(key.Pattern, routepolicy.ParamOrg)
		if !tenant || !isWriteMethod(key.Method) || strings.HasPrefix(key.Pattern, adminPrefix) {
			continue
		}
		if _, listed := viewerMayWrite[key.String()]; listed {
			continue
		}
		checked++
		code, body := h.send(key.Method, concreteRequestPath(key.Pattern), viewer.token, nil)
		if !refusedByGate(code, body) {
			t.Errorf("%s: viewer got %d %.80q, want a gate refusal", key, code, body)
		}
	}
	if checked < 100 {
		t.Fatalf("only %d tenant writes were checked", checked)
	}
}

func TestACallerOfAnotherOrgReachesNothingOfATenant(t *testing.T) {
	h := newRegressionHarness(t)
	outsider := h.who(t, principalOtherOrg)
	for _, key := range h.routable(t) {
		pattern := key.Pattern
		if !hasParam(pattern, routepolicy.ParamProject) && !hasParam(pattern, routepolicy.ParamOrg) {
			continue
		}
		if _, public := anonymousMayReach[key.String()]; public || isPublicProjectRoute(pattern) && !strings.HasPrefix(pattern, orgsPrefix) {
			continue
		}
		code, body := h.send(key.Method, concreteRequestPath(pattern), outsider.token, nil)
		if !refusedByGate(code, body) {
			t.Errorf("%s: an org-B member got %d %.80q on org A's resource, want a gate refusal", key, code, body)
		}
	}
}

// TestEveryOrgRouteRefusesTheOtherTenant swaps {orgId}, and the org half of a
// {orgId}+{projectId} pair, to the other tenant for a full-authority owner.
func TestEveryOrgRouteRefusesTheOtherTenant(t *testing.T) {
	h := newRegressionHarness(t)
	owner := h.who(t, principalOwner)
	checked := 0
	for _, key := range h.routable(t) {
		if !hasParam(key.Pattern, routepolicy.ParamOrg) || strings.HasPrefix(key.Pattern, adminPrefix) {
			continue
		}
		base := concreteRequestPath(key.Pattern)
		swaps := map[string]string{"org": strings.Replace(base, "/"+matrixOrgA, "/"+matrixOrgB, 1)}
		if hasParam(key.Pattern, routepolicy.ParamProject) {
			swaps["project"] = strings.Replace(base, "/"+matrixProjectA, "/"+matrixProjectB, 1)
		}
		for name, path := range swaps {
			checked++
			code, body := h.send(key.Method, path, owner.token, nil)
			if !refusedByGate(code, body) {
				t.Errorf("%s with the %s swapped: org-A owner got %d %.80q, want a gate refusal", key, name, code, body)
			}
		}
	}
	if checked < 10 {
		t.Fatalf("only %d org swaps were checked", checked)
	}
}

// TestASuspendedAccountIsRefusedEverywhere: a suspended account (inactive user)
// holds tokens that still exist; no route may honour them.
func TestASuspendedAccountIsRefusedEverywhere(t *testing.T) {
	h := newRegressionHarness(t)
	for _, name := range []string{principalOwner, "platformAdmin", "orgAdminLegacyPAT"} {
		caller := h.who(t, name)
		reseed := h.reseed
		h.reseed = func() {
			reseed()
			for _, user := range h.platform.Users {
				user.Active = false
			}
		}
		for _, key := range h.routable(t) {
			if _, public := anonymousMayReach[key.String()]; public {
				continue
			}
			code, body := h.send(key.Method, concreteRequestPath(key.Pattern), caller.token, nil)
			if !refusedByGate(code, body) {
				t.Errorf("%s as suspended %s: got %d %.80q, want a gate refusal", key, name, code, body)
			}
		}
		h.reseed = reseed
	}
}

// TestARouterRefusalOfALegacyTokenMatchesTheTable: whatever the router refuses
// a non-session credential for as "needs a signed-in session" must be marked
// SessionOnly in the table, so the matrix pins it for every principal.
func TestSessionOnlyRoutesAreMarkedInTheTable(t *testing.T) {
	h := newRegressionHarness(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	legacy := h.who(t, "platformAdminLegacyPAT")
	marked := 0
	for _, key := range h.routable(t) {
		_, body := h.send(key.Method, concreteRequestPath(key.Pattern), legacy.token, nil)
		refusesNonSession := strings.Contains(body, "signed-in session")
		row, ok := index[key]
		if !ok {
			continue
		}
		if row.HiddenFromOthers {
			// Answers a non-session caller as an unmounted route does; the
			// matrix pins it as a 404 for every principal.
			continue
		}
		if refusesNonSession != row.SessionOnly {
			t.Errorf("%s: the router refusing a non-session token = %v, the table's SessionOnly = %v", key, refusesNonSession, row.SessionOnly)
		}
		if row.SessionOnly {
			marked++
		}
	}
	if marked < 10 {
		t.Fatalf("only %d session-only routes found", marked)
	}
}

// notServableStillServed is the whole list of calls a project under teardown
// or restore keeps answering, decided once.
func notServableStillServed(method, path string) bool {
	switch {
	case method == http.MethodDelete && strings.HasPrefix(path, "/api/provision/"+matrixProjectA):
		return true
	case strings.HasPrefix(path, "/api/provision/"+matrixProjectA):
		return true // provision status, backups, deletion cancel and restore follow-up
	case method == http.MethodGet && strings.HasSuffix(strings.TrimSuffix(path, "/"), "/info"):
		return true
	case method == http.MethodGet && strings.HasSuffix(path, "/members/") && strings.HasPrefix(path, orgsPrefix):
		return true // the org's own roster of the project; its writes are refused (projectMemberWriteAllowed)
	}
	return false
}

func TestAProjectUnderTeardownIsServedNothing(t *testing.T) {
	for _, status := range []string{string(domain.StatusPendingDeletion), string(domain.StatusDeleting), string(domain.StatusRestoring)} {
		h, principals := policyRouterWith(t, func(project *domain.DatabaseInstance) { project.Status = status })
		harness := &regressionHarness{policyHarness: h, principals: principals}
		owner := harness.who(t, principalOwner)
		checked := 0
		for _, key := range harness.routable(t) {
			if !hasParam(key.Pattern, routepolicy.ParamProject) || !strings.HasPrefix(key.Pattern, "/api/") || strings.HasPrefix(key.Pattern, adminPrefix) {
				continue
			}
			path := concreteRequestPath(key.Pattern)
			if notServableStillServed(key.Method, path) {
				continue
			}
			checked++
			code, body := harness.send(key.Method, path, owner.token, nil)
			if code != http.StatusConflict && !refusedByGate(code, body) {
				t.Errorf("%s while %s: got %d %.80q, want a refusal", key, status, code, body)
			}
		}
		if checked < 100 {
			t.Fatalf("%s: only %d routes checked", status, checked)
		}
	}
}

// TestNoRouteHonoursAMethodOverride: a client must not turn a read or a
// harmless write into a destructive one with a header or a query parameter.
// The answer to a request carrying an override must equal the answer without.
func TestNoRouteHonoursAMethodOverride(t *testing.T) {
	h := newRegressionHarness(t)
	overrides := []struct{ header, query string }{
		{"X-HTTP-Method-Override", ""}, {"X-HTTP-Method", ""}, {"X-Method-Override", ""}, {"", "_method"},
	}
	for _, name := range []string{"anonymous", principalViewer, principalOtherOrg} {
		caller := h.who(t, name)
		for _, key := range h.routable(t) {
			if key.Method != http.MethodGet && key.Method != http.MethodPost {
				continue
			}
			path := concreteRequestPath(key.Pattern)
			baseCode, _ := h.send(key.Method, path, caller.token, nil)
			for _, override := range overrides {
				target, headers := path, map[string]string{}
				if override.header != "" {
					headers[override.header] = "DELETE"
				} else {
					target += "?" + override.query + "=DELETE"
				}
				if code, _ := h.send(key.Method, target, caller.token, headers); code != baseCode {
					t.Errorf("%s as %s: %s%s changed %d into %d", key, name, override.header, override.query, baseCode, code)
				}
			}
		}
	}
}

// pathTricks rewrites a concrete path three ways a proxy and a router may
// disagree about.
func pathTricks(path string) map[string]string {
	segments := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	if len(segments) < 3 {
		return map[string]string{"double slash": "/" + path}
	}
	return map[string]string{
		"double slash":   "//" + strings.TrimPrefix(path, "/"),
		"doubled inside": "/" + segments[0] + "//" + segments[1] + "/" + segments[2],
		"encoded slash":  "/" + segments[0] + "%2f" + segments[1] + "/" + segments[2],
		"dot segment":    "/" + segments[0] + "/./" + segments[1] + "/" + segments[2],
		"parent segment": "/" + segments[0] + "/" + segments[1] + "/../" + segments[1] + "/" + segments[2],
		"encoded parent": "/" + segments[0] + "/%2e%2e/" + segments[0] + "/" + segments[1] + "/" + segments[2],
		"trailing dots":  path + "/..;/",
	}
}

// TestPathTricksNeverOpenARoute: with no credential, or the wrong tenant's,
// no rewrite of a path may be answered by a handler.
func TestPathTricksNeverOpenARoute(t *testing.T) {
	h := newRegressionHarness(t)
	for _, name := range []string{"anonymous", principalOtherOrg} {
		caller := h.who(t, name)
		for _, key := range h.routable(t) {
			if _, public := anonymousMayReach[key.String()]; public || key.Method == http.MethodConnect || key.Method == http.MethodTrace {
				continue
			}
			for trick, target := range pathTricks(concreteRequestPath(key.Pattern)) {
				code, body := h.send(key.Method, target, caller.token, nil)
				if code < 300 && !strings.HasPrefix(target, "/healthz") {
					t.Errorf("%s as %s via %s (%s): got %d %.60q", key, name, trick, target, code, body)
				}
			}
		}
	}
}

// TestAnIdOfAnotherTenantNeverRidesInAPathParam: an org-A owner puts org B's
// project, an encoded traversal to it, or another org's user in the id.
func TestAnIdOfAnotherTenantNeverRidesInAPathParam(t *testing.T) {
	h := newRegressionHarness(t)
	owner := h.who(t, principalOwner)
	forged := []string{matrixProjectB, matrixProjectA + "%2f..%2f" + matrixProjectB, matrixProjectA + "/../" + matrixProjectB, matrixProjectB + "%00"}
	for _, key := range h.routable(t) {
		if !hasParam(key.Pattern, routepolicy.ParamProject) || isPublicProjectRoute(key.Pattern) && !strings.HasPrefix(key.Pattern, orgsPrefix) {
			continue
		}
		if strings.HasPrefix(key.Pattern, adminPrefix) {
			continue
		}
		for _, id := range forged {
			target := strings.Replace(concreteRequestPath(key.Pattern), matrixProjectA, id, 1)
			code, body := h.send(key.Method, target, owner.token, nil)
			if code < 400 || code >= 500 {
				t.Errorf("%s with project %q: org-A owner got %d %.60q", key, id, code, body)
			}
		}
	}
}

// TestUserIdRoutesRefuseTheUnauthorised: every route naming a {userId}
// refuses a caller without the authority over that user, whoever the id names.
func TestUserIdRoutesRefuseTheUnauthorised(t *testing.T) {
	h := newRegressionHarness(t)
	checked := 0
	for _, key := range h.routable(t) {
		if !hasParam(key.Pattern, "userId") {
			continue
		}
		for _, name := range []string{principalViewer, "orgDeveloper", principalOtherOrg} {
			caller := h.who(t, name)
			for _, id := range []string{policyOtherOrgID, policyOwnerID, matrixAdminID} {
				target := concreteRequestPath(strings.ReplaceAll(key.Pattern, "{userId}", id))
				checked++
				code, body := h.send(key.Method, target, caller.token, nil)
				if key.Method == http.MethodGet && strings.Contains(key.Pattern, "/end-users/") && name != principalOtherOrg {
					continue // a project member may read its own project's end users
				}
				if !refusedByGate(code, body) {
					t.Errorf("%s as %s on user %s: got %d %.80q", key, name, id, code, body)
				}
			}
		}
	}
	if checked < 20 {
		t.Fatalf("only %d userId calls checked", checked)
	}
}
