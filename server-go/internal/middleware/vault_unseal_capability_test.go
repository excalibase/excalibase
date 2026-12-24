package middleware

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

var patternPart = regexp.MustCompile(`\{[^}]*\}|\*`)

// opened is every call of the route table that both the IAM gate and the capability gate let a token with these
// permissions make, as its service account (which holds the platform role).
func opened(t *testing.T, permissions ...string) []string {
	t.Helper()
	token := &domain.AccessToken{Name: "unlock", Permissions: permissions}
	caller := decision.Caller{UserID: "usr-unlock", PlatformAdmin: true, Capabilities: permissions}
	var calls []string
	for _, row := range routepolicy.Table() {
		path := patternPart.ReplaceAllString(row.Pattern, "x1")
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			match, found := routepolicy.LookupMatch(method, path)
			if !found {
				continue
			}
			got := decision.Decide(decision.Input{Row: match.Row, Method: method, Caller: caller})
			if _, reached := serveWithToken(t, token, method, path); reached && (got.Allowed || got.OutOfScope) {
				if call := method + " " + match.Row.Pattern; !slices.Contains(calls, call) {
					calls = append(calls, call)
				}
			}
		}
	}
	slices.Sort(calls)
	return calls
}

// EXC-1216: vault:unseal opens the unseal call and nothing else; a capability token may always ask who it is.
func TestVaultUnsealOpensTheUnsealCallAlone(t *testing.T) {
	want := []string{"GET /api/auth/me", "POST /api/vault/unseal"}
	if got := opened(t, "vault:unseal"); !slices.Equal(got, want) {
		t.Fatalf("vault:unseal opens %v, want %v", got, want)
	}
}

// And nothing else opens it, the installer's capabilities included where vault:unseal is not among them.
func TestNoOtherCapabilityOpensUnseal(t *testing.T) {
	for _, permission := range []string{"vault:init", "vault:status", "vault:read:pki/signing/*", "projects:info:read",
		"projects:wake", "policies:read", "email:send", "s3gateway:serve", "triage:read", "triage:write",
		"service-tokens:manage:svc-auth", "vault:seal", "vault:unsealx", "vaults:unseal"} {
		if calls := opened(t, permission); slices.Contains(calls, "POST /api/vault/unseal") {
			t.Errorf("%s opens unseal", permission)
		}
	}
}
