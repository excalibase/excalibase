package decision

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// Every call the platform-bootstrap Job makes with its own token (charts/platform-aio/files/bootstrap*.sh).
// With the IAM gate always on, a refusal of any of them fails the install, so each must be allowed or left
// to the gates below (the capability gate), never refused.
func TestTheBootstrapJobsCallsAreNotRefused(t *testing.T) {
	bootstrap := Caller{UserID: "usr-bootstrap", PlatformAdmin: true, Capabilities: []string{
		"service-tokens:manage:svc-auth", "vault:init", "vault:unseal", "vault:status"}}
	calls := []struct{ method, path string }{
		{http.MethodGet, "/api/auth/me"},
		{http.MethodPost, "/api/admin/service-accounts/"},
		{http.MethodGet, "/api/admin/service-accounts/svc-auth/tokens"},
		{http.MethodPost, "/api/auth/tokens/"},
		{http.MethodDelete, "/api/auth/tokens/abc123"},
		{http.MethodGet, "/api/vault/status"},
		{http.MethodPost, "/api/vault/init"},
		{http.MethodPost, "/api/vault/unseal"},
	}
	for _, call := range calls {
		t.Run(call.method+" "+call.path, func(t *testing.T) {
			match, found := routepolicy.LookupMatch(call.method, call.path)
			if !found {
				t.Fatalf("no route row for %s %s", call.method, call.path)
			}
			got := Decide(Input{Row: match.Row, Method: call.method, Caller: bootstrap})
			if !got.Allowed && !got.OutOfScope {
				t.Fatalf("the bootstrap token is refused: status %d reason %s", got.Status, got.Reason)
			}
		})
	}
}
