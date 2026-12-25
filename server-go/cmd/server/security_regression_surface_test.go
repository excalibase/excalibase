package main

import (
	"net/http"
	"strings"
	"testing"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// EXC-730: the public function route and the in-cluster listener, walked
// through the real router.

// TestPublicFunctionRoutesDoNotRevealWhichFunctionsExist: whoever the caller is,
// a name that is not deployed is answered exactly as a deployed one is. The
// matrix deploys httpAction "x" to project A; "ghost" is deployed nowhere.
func TestPublicFunctionRoutesDoNotRevealWhichFunctionsExist(t *testing.T) {
	h := newRegressionHarness(t)
	pairs := [][2]string{
		{"/functions/v1/" + matrixProjectA + "/x", "/functions/v1/" + matrixProjectA + "/ghost"},
		{"/functions/v1/" + matrixProjectA + "/x", "/functions/v1/ghost-project/x"},
		{"/functions/v1/" + matrixProjectA + "/http/x", "/functions/v1/" + matrixProjectA + "/http/ghost"},
		{"/functions/v1/" + matrixProjectA + "/http/x", "/functions/v1/ghost-project/http/x"},
	}
	for _, caller := range h.principals {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, pair := range pairs {
				presentCode, presentBody := h.send(method, pair[0], caller.token, nil)
				absentCode, absentBody := h.send(method, pair[1], caller.token, nil)
				if presentCode != absentCode || presentBody != absentBody {
					t.Errorf("%s %s as %s: %d %.60q, but %s: %d %.60q", method, pair[0], caller.Name, presentCode, presentBody, pair[1], absentCode, absentBody)
				}
			}
		}
	}
}

// TestTheProjectsOwnEndUserStillSeesAMissingFunctionAs404: the gate hides a
// function from strangers only; a token of this project is told it is not there.
func TestTheProjectsOwnEndUserStillSeesAMissingFunctionAs404(t *testing.T) {
	h := newRegressionHarness(t)
	token := endUserToken(t, policySigningKey(t), matrixProjectA, nil)
	for _, path := range []string{
		"/functions/v1/" + matrixProjectA + "/ghost",
		"/functions/v1/" + matrixProjectA + "/http/ghost",
	} {
		if code, body := h.send(http.MethodPost, path, token, nil); code != http.StatusNotFound {
			t.Errorf("POST %s with this project's token: got %d %.80q, want 404", path, code, body)
		}
	}
}

// internalOnlyRoutes is the whole list of routes only the in-cluster listener
// serves, decided once. The edge must answer every one of them as an unmounted
// route, whoever the caller is and whatever credential it holds.
var internalOnlyRoutes = map[string]string{
	"GET /internal/registry/token":                           "the registry's token service, asked by the nodes' image pulls",
	"POST /internal/registry/token":                          "the registry's token service",
	"POST /internal/log-forwarder/ack":                       "the log shipper's own token",
	"POST /internal/log-forwarder/pull":                      "the log shipper's own token",
	"POST /internal/ssh/authorize":                           "the SSH bastion's own capability token, from inside the cluster",
	"POST /internal/ssh/recheck":                             "the SSH bastion's own capability token, from inside the cluster",
	"GET /internal/ssh/events":                               "the SSH bastion's own capability token, from inside the cluster",
	"POST /internal/ssh/report":                              "the SSH bastion's own capability token, from inside the cluster",
	"POST /internal/email/send":                              "the auth service's email:send token; auth calls PROVISIONING_URL on the internal port",
	"POST /internal/runtime/functions/{fnId}/metadata":       "a project's function runtime, by its runtime token",
	"POST /internal/runtime/projects/{projectId}/scheduler":  "a project's function runtime (ctx.scheduler), by its runtime token",
	"POST /internal/invoke/{projectId}/{fnId}":               "a project's function runtime (ctx.run*), by its runtime token",
	"POST /internal/storage/{projectId}/upload-url":          "a project's function runtime (ctx.storage), by its runtime token",
	"POST /internal/storage/{projectId}/confirm-upload":      "a project's function runtime (ctx.storage), by its runtime token",
	"POST /internal/storage/{projectId}/download-url":        "a project's function runtime (ctx.storage), by its runtime token",
	"GET /internal/storage/{projectId}/metadata/{storageId}": "a project's function runtime (ctx.storage), by its runtime token",
	"DELETE /internal/storage/{projectId}/{storageId}":       "a project's function runtime (ctx.storage), by its runtime token",
	"POST /internal/s3gateway/authorize":                     "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/bucket":                        "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/buckets":                       "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/delete":                        "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/deletemany":                    "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/mpabort":                       "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/mpcomplete":                    "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/mpcreate":                      "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/mppart":                        "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/mpparts":                       "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/object":                        "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/objects":                       "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/put":                           "the S3 gateway's own capability token, from inside the cluster",
	"POST /internal/s3gateway/putdone":                       "the S3 gateway's own capability token, from inside the cluster",
	"GET /metrics":                                           "Prometheus scrape",
	"HEAD /metrics":                                          "Prometheus scrape",
	"GET /internal/ssh/keys":                                 "the SSH bastion's own capability token, from inside the cluster",
	"GET /internal/ssh/denylist":                             "the SSH bastion's own capability token, from inside the cluster",
	"POST /internal/waker/routes":                            "the waker's own service account token, from inside the cluster",
	"POST /internal/waker/wake":                              "the waker's own service account token, from inside the cluster",
}

// answerOn sends one request to the listener the edge or the cluster reaches.
func (h *regressionHarness) answerOn(internal bool, method, path, token string) (int, string) {
	if internal {
		return h.sendVia(custommw.MarkInternalListener(h.router), method, path, token)
	}
	return h.send(method, path, token, nil)
}

// isUnmounted is the router's answer for a path nothing serves.
func isUnmounted(code int, body string) bool {
	return code == http.StatusNotFound && strings.TrimSpace(body) == "404 page not found"
}

func (h *regressionHarness) internalOnly(t *testing.T) []routepolicy.Key {
	t.Helper()
	var found []routepolicy.Key
	for _, key := range h.routable(t) {
		path := concreteRequestPath(key.Pattern)
		edgeCode, edgeBody := h.answerOn(false, key.Method, path, "")
		clusterCode, clusterBody := h.answerOn(true, key.Method, path, "")
		if isUnmounted(edgeCode, edgeBody) && !isUnmounted(clusterCode, clusterBody) {
			found = append(found, key)
		}
	}
	return found
}

// TestOnlyTheListedRoutesAreInternalOnly: a route that starts answering on the
// in-cluster listener alone has to be decided here, and a listed one that
// stops being internal-only must be noticed too.
func TestOnlyTheListedRoutesAreInternalOnly(t *testing.T) {
	h := newRegressionHarness(t)
	seen := map[string]bool{}
	for _, key := range h.internalOnly(t) {
		seen[key.String()] = true
		if _, listed := internalOnlyRoutes[key.String()]; !listed {
			t.Errorf("%s answers on the in-cluster listener only and is not on the decided list", key)
		}
	}
	for listed := range internalOnlyRoutes {
		if !seen[listed] {
			t.Errorf("internalOnlyRoutes lists %s, which is no longer in-cluster only", listed)
		}
	}
}

// TestTheEdgeNeverAnswersAnInternalOnlyRoute: not for any principal, a platform
// admin's session included. The gates that narrow a service, deploy or metrics
// token run before routing and refuse such a token with 403 on any path; that
// is the only other answer, and it carries no data.
func TestTheEdgeNeverAnswersAnInternalOnlyRoute(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	for _, key := range h.internalOnly(t) {
		for _, caller := range h.principals {
			code, body := h.answerOn(false, key.Method, concreteRequestPath(key.Pattern), caller.token)
			if !isUnmounted(code, body) && !refusedAs(http.StatusForbidden, code, body) {
				t.Errorf("%s as %s on the edge listener: got %d %.60q, want the unmounted route's 404 or a token gate's 403", key, caller.Name, code, body)
			}
		}
	}
}

// TestNoStudioCredentialWorksOnTheInternalListener: the in-cluster routes keep
// their own credentials (the shipper's token, the registry's basic auth). A
// Studio session, a PAT or a service token is not one, even from inside the
// cluster. The scrape endpoint holds no data a credential would open.
func TestNoStudioCredentialWorksOnTheInternalListener(t *testing.T) {
	t.Parallel()
	h := newRegressionHarness(t)
	for _, key := range h.internalOnly(t) {
		if strings.HasSuffix(key.Pattern, "/metrics") {
			continue
		}
		for _, caller := range h.principals {
			code, body := h.answerOn(true, key.Method, concreteRequestPath(key.Pattern), caller.token)
			if code >= 200 && code < 300 {
				t.Errorf("%s as %s on the internal listener: got %d %.60q", key, caller.Name, code, body)
			}
		}
	}
}
