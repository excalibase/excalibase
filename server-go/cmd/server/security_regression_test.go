package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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
	return h.sendTo(h.router, method, target, token, headers)
}

// sendVia is send through another listener's wrapping of the same router.
func (h *regressionHarness) sendVia(serve http.Handler, method, target, token string) (int, string) {
	return h.sendTo(serve, method, target, token, nil)
}

func (h *regressionHarness) sendTo(serve http.Handler, method, target, token string, headers map[string]string) (int, string) {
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
	serve.ServeHTTP(recorder, req)
	return recorder.Code, recorder.Body.String()
}

// routable is every mounted route a request can be aimed at; CORS preflight is
// answered above routing and names no tenant, and CONNECT is a proxy request
// the Go server never routes.
func (h *regressionHarness) routable(t *testing.T) []routepolicy.Key {
	t.Helper()
	var keys []routepolicy.Key
	for _, key := range mountedRoutes(t, h.router) {
		if key.Method != http.MethodOptions && key.Method != http.MethodConnect {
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

// refusedAs is a gate refusal with exactly this status. Where a caller must not
// learn whether a tenant resource exists (an outsider), 403 versus 404 is the
// leak, so the status is asserted, not only that something refused.
func refusedAs(want, code int, body string) bool {
	return code == want && isGateRefusal(body)
}

// unauthenticated is the answer to a caller with no usable credential: 401, or
// the unmounted route's 404 on the in-cluster-only routes.
func unauthenticated(code int, body string) bool {
	return refusedAs(http.StatusUnauthorized, code, body) || (code == http.StatusNotFound && isGateRefusal(body))
}

// whyLinkToken is why a file link needs no sign-in: its own short-lived token is the credential (EXC-1076).
const whyLinkToken = "a file link: its own HMAC token is the credential; any failure is the same 404"

// anonymousMayReach is the whole list of routes a caller with no credential
// may reach the handler of, decided once. Anything not listed must refuse.
var anonymousMayReach = map[string]string{
	"GET /api/auth/oauth/providers":                         "sign-in page",
	"GET /api/auth/oauth/{provider}/callback":               whySignIn,
	"GET /api/auth/oauth/{provider}/start":                  whySignIn,
	"GET /api/auth/setup-status":                            "first-run probe, names no tenant",
	"GET /api/config":                                       "public Studio config",
	"GET /api/setup/status":                                 "first-run probe, rate limited",
	"GET /api/sites/github/callback":                        "GitHub app install redirect",
	"POST /api/sites/github/webhook":                        "signed webhook",
	"GET /api/vault/pki/public-key":                         "a public key",
	"GET /api/vault/status":                                 "seal state only; full status needs a session",
	"GET /healthz":                                          "liveness",
	"GET /readyz":                                           "readiness",
	"GET /storage/v1/object/public/{projectId}/{bucket}/*":  "public bucket reads, gated by the bucket's public flag",
	"HEAD /storage/v1/object/public/{projectId}/{bucket}/*": "public bucket reads, gated by the bucket's public flag",
	"GET /storage/v1/public-origin/projects/{projectId}/buckets/{bucketId}/*":  "the public origin, serves public buckets only",
	"HEAD /storage/v1/public-origin/projects/{projectId}/buckets/{bucketId}/*": "the public origin, serves public buckets only",
	"GET /storage/v1/object/sign/{projectId}/{bucket}/*":                       whyLinkToken,
	"HEAD /storage/v1/object/sign/{projectId}/{bucket}/*":                      whyLinkToken,
	"PUT /storage/v1/object/upload/{projectId}/{bucket}/{uploadId}":            whyLinkToken,
	"GET /storage/v1/object/held-backup/{orgId}/{backupId}":                    whyLinkToken,
	"HEAD /storage/v1/object/held-backup/{orgId}/{backupId}":                   whyLinkToken,
	"POST /api/auth/login":                 whySignIn,
	"POST /api/auth/login/mfa":             "second sign-in step",
	"POST /api/auth/logout":                "ends the caller's own session",
	"POST /api/auth/register":              "sign-up",
	"POST /api/auth/account/delete/cancel": "token-bearing cancel of an account deletion, rate limited (EXC-989)",
	"POST /api/auth/account/delete/now":    "token-bearing delete now of an account deletion, rate limited (EXC-1111c)",
	"POST /api/email/reset/confirm":        "token-bearing reset",
	"POST /api/email/reset/check":          "read-only check of a reset link, rate limited",
	"POST /api/auth/email-change/revert":   "token-bearing undo of a change of address (EXC-988)",
	"POST /api/email/reset/send":           "reset mail, rate limited",
	"POST /api/email/verify/confirm":       "token-bearing verification",
	"POST /api/email/verify/resend":        "verification mail, rate limited",
}

// metricsMethods: /metrics is the read-only scrape endpoint on the internal listener.
var metricsMethods = []string{"GET", "HEAD"}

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
		if !unauthenticated(code, body) {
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
var viewerMayWrite = map[string]string{
	"PUT /storage/v1/object/upload/{projectId}/{bucket}/{uploadId}": whyLinkToken + " (it answers a caller without the token the uniform 404, a viewer included)",
}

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
		code, body := h.answerOn(internalOnlyRoutes[key.String()] != "", key.Method, concreteRequestPath(key.Pattern), viewer.token)
		// Routes with their own credential (end-user JWT, runtime secret) do not
		// know a studio viewer at all: 401, not 403.
		want := http.StatusForbidden
		if isPublicProjectRoute(key.Pattern) && !strings.HasPrefix(key.Pattern, orgsPrefix) {
			want = http.StatusUnauthorized
		}
		if !refusedAs(want, code, body) {
			t.Errorf("%s: viewer got %d %.80q, want %d", key, code, body, want)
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
		if strings.HasPrefix(pattern, adminPrefix) {
			continue // platform-permission routes answer 403 and are walked by the admin test
		}
		if !refusedAs(http.StatusNotFound, code, body) {
			t.Errorf("%s: an org-B member got %d %.80q on org A's resource, want 404 so the id confirms nothing", key, code, body)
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
		// A link's own token binds the org: no identity opens it, and the anonymous walk lists it.
		if anonymousMayReach[key.String()] == whyLinkToken {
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
			if !refusedAs(http.StatusNotFound, code, body) {
				t.Errorf("%s with the %s swapped: org-A owner got %d %.80q, want 404", key, name, code, body)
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
	t.Parallel()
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
			if !unauthenticated(code, body) {
				t.Errorf("%s as suspended %s: got %d %.80q, want 401 (or the unmounted 404)", key, name, code, body)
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

// notServableStillServed is the whole list of calls a project in the given
// status keeps answering, decided once and written out here rather than read
// back from the gate (project_access.go servingAllows): a teardown must not
// let a status poll, a purge or a restore follow-up open the rest.
func notServableStillServed(status, method, path string) bool {
	provision := "/api/provision/" + matrixProjectA
	readOnly := method == http.MethodGet || method == http.MethodHead
	switch {
	case path == provision || path == provision+"/":
		return readOnly || method == http.MethodDelete
	case path == provision+"/backups/purge":
		return method == http.MethodPost && status != string(domain.StatusPendingDeletion)
	case path == provision+"/deletion/cancel":
		return method == http.MethodPost && status == string(domain.StatusPendingDeletion)
	case path == "/api/projects/"+matrixProjectA+"/info" || path == "/api/projects/"+matrixProjectA+"/info/":
		return method == http.MethodGet
	case method == http.MethodGet && strings.HasSuffix(path, "/members/") && strings.HasPrefix(path, orgsPrefix):
		return true // the org's own roster of the project; its writes are refused (projectMemberWriteAllowed)
	}
	rest, ok := strings.CutPrefix(path, provision+"/backup/")
	followsRestore := path == provision+"/backup/list" || (ok && strings.HasPrefix(rest, "restore/") && !strings.Contains(strings.TrimPrefix(rest, "restore/"), "/"))
	return status == string(domain.StatusRestoring) && method == http.MethodGet && followsRestore
}

func TestAProjectUnderTeardownIsServedNothing(t *testing.T) {
	for _, status := range []string{string(domain.StatusPendingDeletion), string(domain.StatusDeleting), string(domain.StatusRestoring)} {
		h, principals := policyRouterWith(t, func(project *domain.DatabaseInstance) { project.Status = status })
		harness := &regressionHarness{policyHarness: h, principals: principals}
		refused, served := 0, 0
		for _, key := range harness.routable(t) {
			if !teardownScoped(key) {
				continue
			}
			if harness.checkTeardownCall(t, key, status) {
				served++
			} else {
				refused++
			}
		}
		if refused < 100 || served < 3 {
			t.Fatalf("%s: checked %d refused and %d kept routes", status, refused, served)
		}
	}
}

// teardownScoped is a project route a teardown walk drives.
func teardownScoped(key routepolicy.Key) bool {
	named := hasParam(key.Pattern, routepolicy.ParamProject) && strings.HasPrefix(key.Pattern, "/api/") && !strings.HasPrefix(key.Pattern, adminPrefix)
	return named && key.Method != http.MethodConnect && key.Method != http.MethodTrace
}

// checkTeardownCall drives one route as the org owner and reports whether it is
// one of the calls the project keeps answering.
func (h *regressionHarness) checkTeardownCall(t *testing.T, key routepolicy.Key, status string) bool {
	t.Helper()
	wantReason := domain.NotServableReason(status)
	path := concreteRequestPath(key.Pattern)
	code, body := h.send(key.Method, path, h.who(t, principalOwner).token, nil)
	// The org handler words the same 409 with a status field of its own.
	notServable := code == http.StatusConflict && strings.Contains(body, `"error":"`+wantReason+`"`)
	kept := notServableStillServed(status, key.Method, path)
	switch {
	case kept && notServable:
		t.Errorf("%s while %s: refused as not servable, but the call is on the keep-answering list", key, status)
	case !kept && !notServable:
		t.Errorf("%s while %s: got %d %.80q, want 409 %q", key, status, code, body, wantReason)
	}
	return kept
}

// TestNoRouteHonoursAMethodOverride: a client must not turn a read or a
// harmless write into a destructive one with a header or a query parameter.
// The answer to a request carrying an override must equal the answer without.
func TestNoRouteHonoursAMethodOverride(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"anonymous", principalViewer, principalOtherOrg} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newRegressionHarness(t)
			caller := h.who(t, name)
			checked := 0
			for _, key := range h.routable(t) {
				if key.Method == http.MethodGet || key.Method == http.MethodPost {
					h.checkOverrides(t, key, name, caller)
					checked += len(methodOverrides)
				}
			}
			t.Logf("cells checked: %d overrides as %s", checked, name)
		})
	}
}

// methodOverrides are the spellings a client or proxy may honour.
var methodOverrides = []struct{ header, query string }{
	{"X-HTTP-Method-Override", ""}, {"X-HTTP-Method", ""}, {"X-Method-Override", ""}, {"", "_method"},
}

func (h *regressionHarness) checkOverrides(t *testing.T, key routepolicy.Key, name string, caller principal) {
	t.Helper()
	path := concreteRequestPath(key.Pattern)
	baseCode, _ := h.send(key.Method, path, caller.token, nil)
	for _, override := range methodOverrides {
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

// publicPrefixes are public mounts a path may start under before climbing out
// of them with ".." into a private route. A wildcard mount is left out: it
// takes the dots as part of an object name.
var publicPrefixes = []string{"/api/auth/login", "/api/config", "/api/setup/status", "/healthz"}

// pathTricks rewrites a concrete path the ways a proxy and a router may
// disagree about, including climbing out of a public mount with "..".
func pathTricks(path string) map[string]string {
	segments := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
	tricks := map[string]string{"double slash": "/" + path, "trailing dots": path + "/..;/"}
	if len(segments) == 3 {
		tricks["doubled inside"] = "/" + segments[0] + "//" + segments[1] + "/" + segments[2]
		tricks["encoded slash"] = "/" + segments[0] + "%2f" + segments[1] + "/" + segments[2]
		tricks["dot segment"] = "/" + segments[0] + "/./" + segments[1] + "/" + segments[2]
		tricks["parent segment"] = "/" + segments[0] + "/" + segments[1] + "/../" + segments[1] + "/" + segments[2]
		tricks["encoded parent"] = "/" + segments[0] + "/%2e%2e/" + segments[0] + "/" + segments[1] + "/" + segments[2]
	}
	for _, prefix := range publicPrefixes {
		climb := strings.Repeat("/..", strings.Count(prefix, "/"))
		tricks["out of "+prefix] = prefix + climb + path
		tricks["encoded out of "+prefix] = prefix + strings.ReplaceAll(climb, "..", "%2e%2e") + path
	}
	return tricks
}

// unrouted is what the router answers for a path no route matches.
func unrouted(code int, body string) bool {
	return (code == http.StatusNotFound && strings.TrimSpace(body) == "404 page not found") || code == http.StatusMethodNotAllowed
}

// TestPathTricksNeverChangeTheAnswer: a rewritten path is either not routed at
// all or answered exactly as the clean path is. A router that cleans paths then
// owes the same refusal; one that does not owes a 404; neither may answer
// with a handler's data, a 5xx, or a different gate's verdict. The principals
// include one per gate that reads the path: capability, metrics key, deploy token.
func TestPathTricksNeverChangeTheAnswer(t *testing.T) {
	t.Parallel()
	var checked atomic.Int64
	t.Run("callers", func(t *testing.T) {
		for _, name := range []string{"anonymous", principalOtherOrg, "svcAuthToken", "metricsKey", "siteDeployToken"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				h := newRegressionHarness(t)
				caller := h.who(t, name)
				for _, key := range h.routable(t) {
					if _, public := anonymousMayReach[key.String()]; !public && key.Method != http.MethodTrace {
						checked.Add(int64(h.checkTricks(t, key, name, caller)))
					}
				}
			})
		}
	})
	t.Logf("cells checked: %d tricked calls", checked.Load())
	if checked.Load() < 5000 {
		t.Fatalf("only %d tricked calls were checked", checked.Load())
	}
}

// answerMayDiffer is whether a tricked path may be answered differently from the
// clean one: not routed, absorbed into an id, or refused more strictly.
func answerMayDiffer(trick string, code int, body string) bool {
	// ".." and trailing dots can land inside an id or wildcard segment; the
	// not-found that follows discloses nothing. A climb out of a public mount
	// gets no such allowance.
	absorbed := code == http.StatusNotFound && (trick == "parent segment" || trick == "trailing dots")
	// A gate that reads the path may refuse a tricked path it would admit clean
	// (default-deny): stricter, never looser.
	stricter := ((code == http.StatusUnauthorized || code == http.StatusForbidden) && isGateRefusal(body)) || code == http.StatusTooManyRequests
	return unrouted(code, body) || absorbed || stricter
}

// checkTricks sends every rewrite of one route and returns how many it sent.
func (h *regressionHarness) checkTricks(t *testing.T, key routepolicy.Key, name string, caller principal) int {
	t.Helper()
	path := concreteRequestPath(key.Pattern)
	baseCode, _ := h.send(key.Method, path, caller.token, nil)
	sent := 0
	for trick, target := range pathTricks(path) {
		sent++
		code, body := h.send(key.Method, target, caller.token, nil)
		if code != baseCode && !answerMayDiffer(trick, code, body) {
			t.Errorf("%s as %s via %s (%s): got %d %.60q, the clean path answers %d", key, name, trick, target, code, body, baseCode)
		}
	}
	return sent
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
			if code != http.StatusNotFound {
				t.Errorf("%s with project %q: org-A owner got %d %.60q, want 404", key, id, code, body)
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
		if hasParam(key.Pattern, "userId") {
			checked += h.checkUserIDRoute(t, key)
		}
	}
	if checked < 20 {
		t.Fatalf("only %d userId calls checked", checked)
	}
}

func (h *regressionHarness) checkUserIDRoute(t *testing.T, key routepolicy.Key) int {
	t.Helper()
	sent := 0
	for _, name := range []string{principalViewer, "orgDeveloper", principalOtherOrg} {
		caller := h.who(t, name)
		// A project member may read its own project's end users.
		memberRead := key.Method == http.MethodGet && strings.Contains(key.Pattern, "/end-users/") && name != principalOtherOrg
		for _, id := range []string{policyOtherOrgID, policyOwnerID, matrixAdminID} {
			sent++
			code, body := h.send(key.Method, concreteRequestPath(strings.ReplaceAll(key.Pattern, "{userId}", id)), caller.token, nil)
			if !memberRead && !refusedByGate(code, body) {
				t.Errorf("%s as %s on user %s: got %d %.80q", key, name, id, code, body)
			}
		}
	}
	return sent
}

// adminPrefixes are the routes that belong to the platform operator, named here
// rather than read from the table: a route added under one of them with no
// permission gate is refused to a customer or fails here.
var adminPrefixes = []string{adminPrefix, "/api/capacity", "/api/auth/users", "/api/parameter-groups", "/api/vault"}

func isAdminRoute(pattern string) bool {
	for _, prefix := range adminPrefixes {
		if strings.HasPrefix(pattern, prefix) {
			return true
		}
	}
	return false
}

// TestNoCustomerCredentialReachesAnAdminRoute: every admin route refuses every
// credential that is not a platform operator's, whatever its role in an org.
func TestNoCustomerCredentialReachesAnAdminRoute(t *testing.T) {
	h := newRegressionHarness(t)
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	customers := []string{principalOwner, principalViewer, principalOtherOrg, "orgDeveloper", "orgAdmin", "orgAdminLegacyPAT", "scopedWritePAT", "orgAdminReadOnlyPAT"}
	checked := 0
	for _, key := range h.routable(t) {
		_, public := anonymousMayReach[key.String()]
		if public || !(isAdminRoute(key.Pattern) || index[key].Permission != "") {
			continue
		}
		for _, name := range customers {
			checked++
			code, body := h.send(key.Method, concreteRequestPath(key.Pattern), h.who(t, name).token, nil)
			if !refusedAs(http.StatusForbidden, code, body) && !refusedAs(http.StatusNotFound, code, body) {
				t.Errorf("%s as %s: got %d %.80q, want 403 or 404", key, name, code, body)
			}
		}
	}
	if checked < 200 {
		t.Fatalf("only %d admin calls were checked", checked)
	}
}

// TestRestrictedTokensStayInsideTheirLimits: a token bound to another project
// finds this one absent, and a read-only token is refused every write.
func TestRestrictedTokensStayInsideTheirLimits(t *testing.T) {
	h := newRegressionHarness(t)
	boundChecked, readOnlyChecked := 0, 0
	for _, key := range h.routable(t) {
		if hasParam(key.Pattern, routepolicy.ParamProject) && strings.HasPrefix(key.Pattern, "/api/projects/") {
			boundChecked++
			h.expectRefusal(t, key, "patBoundToOtherProject", http.StatusNotFound)
		}
		if readOnlyWriteRoute(key) {
			readOnlyChecked++
			h.expectRefusal(t, key, "orgAdminReadOnlyPAT", http.StatusForbidden)
		}
	}
	if boundChecked < 100 || readOnlyChecked < 100 {
		t.Fatalf("checked %d bound and %d read-only calls", boundChecked, readOnlyChecked)
	}
}

// readOnlyWriteRoute is a tenant write a read-only token is walked against.
func readOnlyWriteRoute(key routepolicy.Key) bool {
	_, public := anonymousMayReach[key.String()]
	return isWriteMethod(key.Method) && strings.HasPrefix(key.Pattern, "/api/") && !isAdminRoute(key.Pattern) && !public
}

// expectRefusal drives one route as the named principal and wants this status.
func (h *regressionHarness) expectRefusal(t *testing.T, key routepolicy.Key, name string, want int) {
	t.Helper()
	code, body := h.send(key.Method, concreteRequestPath(key.Pattern), h.who(t, name).token, nil)
	if !refusedAs(want, code, body) {
		t.Errorf("%s as %s: got %d %.80q, want %d", key, name, code, body, want)
	}
}

// TestACapabilityTokenCannotEscapeIntoAnotherVaultSecret: svc-auth may read
// pki/signing/*. An escaped or dotted path into the vault wildcard must not
// authorise as that and be served as another secret, so every such form is
// refused by the capability gate itself, not left to the vault handler.
func TestACapabilityTokenCannotEscapeIntoAnotherVaultSecret(t *testing.T) {
	h := newRegressionHarness(t)
	caller := h.who(t, "svcAuthToken")
	const secret = "projects/" + matrixProjectA + "/credentials/postgres"
	targets := []string{
		"/api/vault/secrets/pki/signing/%2e%2e/%2e%2e/" + secret,
		"/api/vault/secrets/pki/signing/../../" + secret,
		"/api/vault/secrets/pki/signing/..%2f..%2f" + secret,
		"/api/vault/secrets/pki%2fsigning/public",
		"/api/vault/secrets/pki/signing/./public",
		"/api/vault/secrets/" + secret,
	}
	for _, target := range targets {
		code, body := h.send(http.MethodGet, target, caller.token, nil)
		if !refusedAs(http.StatusForbidden, code, body) {
			t.Errorf("GET %s: got %d %.80q, want the capability gate's 403", target, code, body)
		}
	}
}
