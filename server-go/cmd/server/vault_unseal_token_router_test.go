package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// EXC-1216: through the whole router, a token holding vault:unseal reaches the unseal call, may ask who it is,
// and is refused on every other route of the policy table, in both deployment modes.
func TestAVaultUnsealTokenOpensOnlyUnsealThroughTheRouter(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatalf("route policy table: %v", err)
	}
	for _, mode := range []string{"cloud", "selfhosted"} {
		t.Run(mode, func(t *testing.T) {
			harness, _ := policyRouterInMode(t, mode, func(*domain.DatabaseInstance) {}, func(*handlerDeps) {})
			var made []principal
			addCapability(harness.platform, &made, "unlockToken", "usr-unlock", []string{"vault:unseal"})
			opened := map[string]bool{"POST /api/vault/unseal": true, "GET /api/auth/me": true}
			reached := 0
			for key := range index {
				if key.Method == http.MethodOptions {
					continue // a browser's preflight, answered to anyone with no credential read
				}
				call := key.Method + " " + key.Pattern
				code, body := harness.request(key.Method, matrixRequestPath(key.Pattern), made[0].token)
				if !opened[call] {
					if code != http.StatusForbidden || !isGateRefusal(body) {
						t.Errorf("%s: got %d %s, want a refusal", call, code, body)
					}
					continue
				}
				reached++
				if code == http.StatusNotFound || isGateRefusal(body) {
					t.Errorf("%s: got %d %s, want the handler", call, code, body)
				}
			}
			if reached != len(opened) {
				t.Errorf("%d of %d opened calls are in the policy table", reached, len(opened))
			}
		})
	}
}
