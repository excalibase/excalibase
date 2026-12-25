package decision

import (
	"net/http"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// EXC-1216: of every route, this gate itself lets vault:unseal through on the unseal call alone, whatever the
// capability gate after it would answer.
func TestTheIAMGateAllowsVaultUnsealTheUnsealRouteAlone(t *testing.T) {
	caller := Caller{UserID: "usr-unlock", PlatformAdmin: true, Capabilities: []string{"vault:unseal"}}
	var allowed []string
	for _, row := range routepolicy.Table() {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			if Decide(Input{Row: row, Method: method, Caller: caller}).Allowed {
				allowed = append(allowed, method+" "+row.Pattern)
			}
		}
	}
	// Decide does not ask whether the row serves the method; the router does.
	want := []string{"POST /api/vault/unseal"}
	if !slices.Equal(slices.Compact(allowed), want) {
		t.Fatalf("allowed %v, want %v", allowed, want)
	}
}
