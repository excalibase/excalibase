package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// EXC-1216: through the whole router, with the policy decision answering, a token holding vault:unseal reaches the
// unseal call, may ask who it is, and is refused on every other route of the policy table, in both modes.
func TestAVaultUnsealTokenOpensOnlyUnsealThroughTheRouter(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"cloud", "selfhosted"} {
		t.Run(mode, func(t *testing.T) {
			source := newEnforceSource()
			harness, _ := policyRouterInMode(t, mode, func(*domain.DatabaseInstance) {}, func(deps *handlerDeps) {
				deps.iamEnforce = enforce.New(enforce.Options{Directory: source, Grants: source})
			})
			source.matrixIAM.platform = harness.platform
			var made []principal
			addCapability(harness.platform, &made, "unlockToken", "usr-unlock", []string{"vault:unseal"})
			checkOnlyUnsealOpens(t, harness, made[0].token)
		})
	}
}

func checkOnlyUnsealOpens(t *testing.T, harness *policyHarness, token string) {
	t.Helper()
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatalf("route policy table: %v", err)
	}
	opened := map[string]bool{"POST /api/vault/unseal": true, "GET /api/auth/me": true}
	reached := 0
	for key := range index {
		if key.Method == http.MethodOptions {
			continue // a browser's preflight, answered to anyone with no credential read
		}
		call := key.Method + " " + key.Pattern
		code, body := harness.request(key.Method, matrixRequestPath(key.Pattern), token)
		switch {
		case !opened[call]:
			if code != http.StatusForbidden || !isGateRefusal(body) {
				t.Errorf("%s: got %d %s, want a refusal", call, code, body)
			}
		// The policy decision words its refusal differently from the gates before it, so go by the status too.
		case code == http.StatusNotFound || code == http.StatusForbidden || code == http.StatusUnauthorized:
			t.Errorf("%s: got %d %s, want the handler", call, code, body)
		default:
			reached++
		}
	}
	if reached != len(opened) {
		t.Errorf("%d of %d opened calls reached their handler", reached, len(opened))
	}
}
