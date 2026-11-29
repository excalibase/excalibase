package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const resetMFAPath = "/api/auth/users/someone/mfa/reset"

// EXC-14: an access token never passed the second step, so it must not be able to clear it. The matrix
// only drives narrowed tokens, which the unrestricted-credential gate already refuses; this drives an
// admin's full access token against the production router.
func TestAdminResetOfTwoStepRefusesAnAdminsAccessTokenOnTheProductionRouter(t *testing.T) {
	harness, _ := policyRouter(t)
	raw := testutil.FixtureToken("admin-full-pat")
	harness.platform.Users["admin-full-pat"] = &domain.User{ID: "admin-full-pat", Role: "platform_admin", Active: true}
	harness.platform.ByHash[auth.HashToken(raw)] = &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: "admin-full-pat"}

	code, body := harness.request(http.MethodPost, resetMFAPath, raw)
	if code != http.StatusForbidden || !strings.Contains(body, "signed-in session") {
		t.Fatalf("an access token reached the reset: %d %s", code, body)
	}
}

func TestAdminResetOfTwoStepIsOpenToAnAdminsSessionOnTheProductionRouter(t *testing.T) {
	harness, principals := policyRouter(t)
	for _, p := range principals {
		if p.Name != "platformAdmin" {
			continue
		}
		code, body := harness.request(http.MethodPost, resetMFAPath, p.token)
		if strings.Contains(body, "signed-in session") || code == http.StatusUnauthorized {
			t.Fatalf("an admin's session must pass the gates: %d %s", code, body)
		}
		return
	}
	t.Fatal("no platformAdmin principal")
}
