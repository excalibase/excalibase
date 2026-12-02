package middleware

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var permsTriage = []string{"triage:read", "triage:write"}

func TestRequiredCapability_TriageRoutes(t *testing.T) {
	cases := []struct {
		method, path, want string
	}{
		{http.MethodGet, "/api/admin/triage/queue", "triage:read"},
		{http.MethodGet, "/api/admin/triage/reviews/7/context", "triage:read"},
		{http.MethodPost, "/api/admin/triage/reviews/7/report", "triage:write"},
		{http.MethodPost, "/api/admin/triage/runs", "triage:write"},
	}
	for _, tc := range cases {
		got, ok := RequiredCapability(tc.method, tc.path)
		if !ok || got.String() != tc.want {
			t.Errorf("%s %s = %q found=%v, want %q", tc.method, tc.path, got.String(), ok, tc.want)
		}
	}
}

func TestRequiredCapability_NothingElseNearTriageIsNamed(t *testing.T) {
	refused := []struct{ method, path string }{
		{http.MethodPost, "/api/admin/triage/queue"},
		{http.MethodGet, "/api/admin/triage/runs"},
		{http.MethodGet, "/api/admin/triage/reviews/7/report"},
		{http.MethodPost, "/api/admin/triage/reviews/7/context"},
		{http.MethodDelete, "/api/admin/triage/reviews/7/report"},
		{http.MethodGet, "/api/admin/triage/reviews/7/context/extra"},
		{http.MethodGet, "/api/admin/triage/reviews/a/b/context"},
		{http.MethodPost, "/api/admin/behaviour/reviews/7/dismiss"},
		{http.MethodGet, "/api/admin/behaviour/reviews"},
		{http.MethodPost, "/api/admin/console/users/u1/suspend"},
	}
	for _, tc := range refused {
		if got, ok := RequiredCapability(tc.method, tc.path); ok {
			t.Errorf("%s %s must name no capability, got %q", tc.method, tc.path, got.String())
		}
	}
}

func TestCapabilityGate_TriageTokenReachesOnlyTheTriageRoutes(t *testing.T) {
	token := &domain.AccessToken{Name: "svc-triage", Permissions: permsTriage}
	allowed := []struct{ method, path string }{
		{http.MethodGet, "/api/admin/triage/queue"},
		{http.MethodGet, "/api/admin/triage/reviews/7/context"},
		{http.MethodPost, "/api/admin/triage/reviews/7/report"},
		{http.MethodPost, "/api/admin/triage/runs"},
	}
	for _, tc := range allowed {
		if code, reached := serveWithToken(t, token, tc.method, tc.path); code != http.StatusOK || !reached {
			t.Errorf("%s %s: code %d reached %v", tc.method, tc.path, code, reached)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/admin/behaviour/reviews"},
		{http.MethodPost, "/api/admin/behaviour/reviews/7/dismiss"},
		{http.MethodPost, "/api/admin/console/users/u1/suspend"},
		{http.MethodGet, "/api/admin/projects"},
		{http.MethodPost, "/api/auth/tokens"},
	} {
		if code, reached := serveWithToken(t, token, tc.method, tc.path); code != http.StatusForbidden || reached {
			t.Errorf("%s %s must be refused: code %d reached %v", tc.method, tc.path, code, reached)
		}
	}
}

func TestCapabilityGate_ReadOnlyTriageTokenCannotWrite(t *testing.T) {
	token := &domain.AccessToken{Name: "svc-triage-ro", Permissions: []string{"triage:read"}}
	if code, _ := serveWithToken(t, token, http.MethodGet, "/api/admin/triage/queue"); code != http.StatusOK {
		t.Fatalf("read: %d", code)
	}
	for _, path := range []string{"/api/admin/triage/reviews/7/report", "/api/admin/triage/runs"} {
		if code, reached := serveWithToken(t, token, http.MethodPost, path); code != http.StatusForbidden || reached {
			t.Errorf("%s: code %d reached %v", path, code, reached)
		}
	}
}

func TestCapabilityGate_OtherServiceTokensAreRefusedOnTriage(t *testing.T) {
	for _, perms := range [][]string{permsAuth, permsGraphql} {
		token := &domain.AccessToken{Name: "svc", Permissions: perms}
		if code, reached := serveWithToken(t, token, http.MethodGet, "/api/admin/triage/queue"); code != http.StatusForbidden || reached {
			t.Errorf("%v: code %d reached %v", perms, code, reached)
		}
	}
}
