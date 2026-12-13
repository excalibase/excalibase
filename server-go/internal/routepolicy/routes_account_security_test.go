package routepolicy

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// A leaked access token must not be able to see or end its owner's browser sessions, nor mint recovery codes.
func TestAccountSecurityRowsAreSessionOnlyAndNameTheirActions(t *testing.T) {
	want := map[string]authz.Action{
		get[0] + " /api/auth/sessions/":               authz.SelfListSessions,
		del[0] + " /api/auth/sessions/{sessionId}":    authz.SelfRevokeSession,
		post[0] + " /api/auth/sessions/revoke-others": authz.SelfRevokeSession,
		post[0] + " /api/auth/mfa/recovery-codes":     authz.SelfManageMFA,
	}
	seen := 0
	for _, row := range Table() {
		action, ok := want[row.Methods[0]+" "+row.Pattern]
		if !ok {
			continue
		}
		seen++
		if row.Action != action || !row.SessionOnly || row.Auth != AuthSession || row.Owner != OwnerNone || !row.Unrestricted {
			t.Errorf("%s %s: %+v", row.Methods[0], row.Pattern, row)
		}
	}
	if seen != len(want) {
		t.Fatalf("want %d account-security rows, found %d", len(want), seen)
	}
}
