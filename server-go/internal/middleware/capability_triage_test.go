package middleware

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	triageQueuePath   = "/api/admin/triage/queue"
	triageContextPath = "/api/admin/triage/reviews/7/context"
	triageReportPath  = "/api/admin/triage/reviews/7/report"
	triageRunsPath    = "/api/admin/triage/runs"
	triageReadCap     = "triage:read"
	triageWriteCap    = "triage:write"
)

var permsTriage = []string{triageReadCap, triageWriteCap}

func TestRequiredCapability_TriageRoutes(t *testing.T) {
	cases := []struct {
		method, path, want string
	}{
		{http.MethodGet, triageQueuePath, triageReadCap},
		{http.MethodGet, triageContextPath, triageReadCap},
		{http.MethodPost, triageReportPath, triageWriteCap},
		{http.MethodPost, triageRunsPath, triageWriteCap},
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
		{http.MethodPost, triageQueuePath},
		{http.MethodGet, triageRunsPath},
		{http.MethodGet, triageReportPath},
		{http.MethodPost, triageContextPath},
		{http.MethodDelete, triageReportPath},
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
		{http.MethodGet, triageQueuePath},
		{http.MethodGet, triageContextPath},
		{http.MethodPost, triageReportPath},
		{http.MethodPost, triageRunsPath},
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
	token := &domain.AccessToken{Name: "svc-triage-ro", Permissions: []string{triageReadCap}}
	if code, _ := serveWithToken(t, token, http.MethodGet, triageQueuePath); code != http.StatusOK {
		t.Fatalf("read: %d", code)
	}
	for _, path := range []string{triageReportPath, triageRunsPath} {
		if code, reached := serveWithToken(t, token, http.MethodPost, path); code != http.StatusForbidden || reached {
			t.Errorf("%s: code %d reached %v", path, code, reached)
		}
	}
}

func TestCapabilityGate_OtherServiceTokensAreRefusedOnTriage(t *testing.T) {
	for _, perms := range [][]string{permsAuth, permsGraphql} {
		token := &domain.AccessToken{Name: "svc", Permissions: perms}
		if code, reached := serveWithToken(t, token, http.MethodGet, triageQueuePath); code != http.StatusForbidden || reached {
			t.Errorf("%v: code %d reached %v", perms, code, reached)
		}
	}
}
