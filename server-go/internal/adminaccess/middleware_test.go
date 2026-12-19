package adminaccess

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/golang-jwt/jwt/v5"
)

const adminHost = "admin.example.test"

func gate(f *accessFixture, withAccess bool) http.Handler {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	cfg := GateConfig{AdminHost: adminHost}
	if withAccess {
		cfg.Verifier = f.verifier
	}
	return Gate(cfg)(ok)
}

func call(h http.Handler, host, path, assertion string) int {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	if assertion != "" {
		req.Header.Set("Cf-Access-Jwt-Assertion", assertion)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func TestGate_TheAdminApiLooksUnmountedOnAnyOtherHost(t *testing.T) {
	f := newFixture(t)
	h := gate(f, true)
	good := f.token(t, nil)
	for _, host := range []string{"app.example.test", "admin.example.test.evil.test", ""} {
		if got := call(h, host, "/api/admin/console/users", good); got != http.StatusNotFound {
			t.Errorf("host %q: got %d, want 404", host, got)
		}
	}
	if got := call(h, "app.example.test", "/api/projects/p1", ""); got != http.StatusOK {
		t.Errorf("customer traffic on the app host must pass untouched, got %d", got)
	}
}

func TestGate_EveryAdminHostRequestNeedsAValidAccessAssertion(t *testing.T) {
	f := newFixture(t)
	h := gate(f, true)
	cases := []struct {
		name      string
		assertion string
		want      int
	}{
		{"valid", f.token(t, nil), http.StatusOK},
		{"missing", "", http.StatusForbidden},
		{"garbage", "abc.def.ghi", http.StatusForbidden},
		{"wrong audience", f.token(t, func(c jwt.MapClaims, _ map[string]any) { c["aud"] = []string{"other"} }), http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := call(h, adminHost, "/api/admin/console/users", tc.assertion); got != tc.want {
				t.Fatalf("got %d want %d", got, tc.want)
			}
		})
	}
}

// The origin is reachable directly with a forged Host header; only the
// assertion proves the request came through Cloudflare Access.
func TestGate_AForgedHostHeaderAloneGetsNothing(t *testing.T) {
	f := newFixture(t)
	h := gate(f, true)
	for _, path := range []string{"/api/admin/projects", "/api/auth/login", "/api/config", "/"} {
		if got := call(h, adminHost, path, ""); got != http.StatusForbidden {
			t.Errorf("%s without an assertion: got %d, want 403", path, got)
		}
	}
}

func TestGate_TheAdminHostServesOnlyTheConsoleAndWhatItNeeds(t *testing.T) {
	f := newFixture(t)
	h := gate(f, true)
	good := f.token(t, nil)
	allowed := []string{"/api/admin/console/users", "/api/auth/me", "/api/config", "/api/capacity", "/api/vault/status", "/api/auth/setup-status", "/", "/assets/index.js", "/admin"}
	for _, path := range allowed {
		if got := call(h, adminHost, path, good); got != http.StatusOK {
			t.Errorf("%s: got %d, want 200", path, got)
		}
	}
	refused := []string{"/api/projects/p1/info", "/api/schema/p1/tables", "/api/provision", "/api/orgs/", "/functions/v1/p1/x", "/storage/v1/x", "/internal/email/send"}
	for _, path := range refused {
		if got := call(h, adminHost, path, good); got != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404", path, got)
		}
	}
}

// Only a self-hosted install reaches this: a cloud install refuses to boot
// without the Access settings (config.CheckAdminHost), so the gate never runs
// open there.
func TestGate_SelfHostedWithoutAnAccessConfigHasTheHostAsItsFence(t *testing.T) {
	f := newFixture(t)
	h := gate(f, false)
	if got := call(h, adminHost, "/api/admin/console/users", ""); got != http.StatusOK {
		t.Errorf("admin host, no Access configured: got %d, want 200", got)
	}
	if got := call(h, "app.example.test", "/api/admin/console/users", ""); got != http.StatusNotFound {
		t.Errorf("app host: got %d, want 404", got)
	}
}

func TestGate_IsOffWithoutAnAdminHost(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := Gate(GateConfig{})(ok)
	if got := call(h, "app.example.test", "/api/admin/console/users", ""); got != http.StatusOK {
		t.Fatalf("got %d, want the request to pass", got)
	}
}

// The in-cluster listener skips the gate for the service-account routes only,
// which the bootstrap Job reaches by service address. The console still needs
// its host and its Access assertion, whichever listener carried the request.
func TestGate_TheInClusterListenerSkipsTheGateForServiceAccountRoutesOnly(t *testing.T) {
	f := newFixture(t)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := Gate(GateConfig{AdminHost: adminHost, Verifier: f.verifier, IsInternal: func(*http.Request) bool { return true }})(ok)
	if got := call(h, "provisioning.svc:8080", "/api/admin/service-accounts/", ""); got != http.StatusOK {
		t.Fatalf("service accounts: got %d, want 200", got)
	}
	for _, path := range []string{"/api/admin/console/users", "/api/admin/projects", "/api/admin/orgs/o1", "/api/admin/console/orgs/o1/tier"} {
		if got := call(h, "provisioning.svc:8080", path, ""); got != http.StatusNotFound {
			t.Errorf("%s over the service address: got %d, want 404", path, got)
		}
		if got := call(h, adminHost, path, ""); got != http.StatusForbidden {
			t.Errorf("%s on the admin host without an assertion, in-cluster listener: got %d, want 403", path, got)
		}
	}
}

// A cloud install with no admin host has no console: every admin route is
// unmounted on every host, the service-account routes excepted.
func TestGate_DisabledConsoleAnswers404EverywhereExceptServiceAccounts(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := Gate(GateConfig{Disabled: true})(ok)
	for _, host := range []string{"app.example.test", "admin.example.test", ""} {
		for _, path := range []string{"/api/admin/console/users", "/api/admin/projects", "/api/admin/orgs/o1", "/api/admin/tiers/free", "/api/admin"} {
			if got := call(h, host, path, ""); got != http.StatusNotFound {
				t.Errorf("host %q %s: got %d, want 404", host, path, got)
			}
		}
		if got := call(h, host, "/api/admin/service-accounts/", ""); got != http.StatusOK {
			t.Errorf("host %q service accounts: got %d, want 200", host, got)
		}
		if got := call(h, host, "/api/projects/p1", ""); got != http.StatusOK {
			t.Errorf("host %q customer traffic: got %d, want 200", host, got)
		}
	}
}

// A self-hosted install (single host included) never sets ADMIN_HOST, so the
// gate stays out of the way and the triage routes answer there: the agent
// reaches them with its service token on the Studio host.
func TestGate_SelfHostedWithoutAdminHostReachesTheTriageRoutes(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	cfg := config.AppConfig{DeploymentMode: "selfhosted"}
	h := Gate(GateConfig{Disabled: cfg.AdminConsoleDisabled(), AdminHost: cfg.AdminHost})(ok)
	for _, path := range []string{"/api/admin/triage/queue", "/api/admin/triage/reviews/7/context", "/api/admin/triage/reviews/7/report"} {
		if got := call(h, "studio.example.test", path, ""); got != http.StatusOK {
			t.Errorf("%s: got %d, want the request to pass the gate", path, got)
		}
	}
}

func TestGate_CloudWithoutAdminHostHidesTheTriageRoutes(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	cfg := config.AppConfig{DeploymentMode: "cloud"}
	h := Gate(GateConfig{Disabled: cfg.AdminConsoleDisabled(), AdminHost: cfg.AdminHost})(ok)
	if got := call(h, "app.example.test", "/api/admin/triage/queue", ""); got != http.StatusNotFound {
		t.Fatalf("got %d, want 404", got)
	}
}

func allowGate(t *testing.T, allow string, verifier Checker) http.Handler {
	t.Helper()
	nets, err := clientaddr.ParseAllowList(allow)
	if err != nil {
		t.Fatal(err)
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return Gate(GateConfig{AdminHost: adminHost, AllowCIDRs: nets, Verifier: verifier})(ok)
}

func callFrom(h http.Handler, remote, host, path string) int {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	req.RemoteAddr = remote
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

// An explicit allow-list is the whole fence when there is no Access: an address inside it is served.
func TestGate_AllowListServesAnAllowedAddressWithoutAccess(t *testing.T) {
	h := allowGate(t, "203.0.113.0/24", nil)
	for _, path := range []string{"/api/admin/console/users", "/api/config", "/"} {
		if got := callFrom(h, "203.0.113.9:4000", adminHost, path); got != http.StatusOK {
			t.Errorf("%s from an allowed address: got %d, want 200", path, got)
		}
	}
}

func TestGate_AllowListRefusesAnAddressOutsideIt(t *testing.T) {
	h := allowGate(t, "203.0.113.0/24", nil)
	for _, path := range []string{"/api/admin/console/users", "/api/auth/login", "/api/config", "/"} {
		if got := callFrom(h, "198.51.100.9:4000", adminHost, path); got != http.StatusForbidden {
			t.Errorf("%s from a blocked address: got %d, want 403", path, got)
		}
	}
	// Other hosts keep looking unmounted whatever the address.
	if got := callFrom(h, "198.51.100.9:4000", "app.example.test", "/api/admin/console/users"); got != http.StatusNotFound {
		t.Errorf("admin API on the app host: got %d, want 404", got)
	}
}

// With both set, the address and the assertion are both demanded.
func TestGate_AllowListAndAccessTogetherNeedBoth(t *testing.T) {
	f := newFixture(t)
	h := allowGate(t, "203.0.113.0/24", f.verifier)
	good := f.token(t, nil)
	call := func(remote, assertion string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
		req.Host, req.RemoteAddr = adminHost, remote
		if assertion != "" {
			req.Header.Set(AssertionHeader, assertion)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	if got := call("203.0.113.9:1", good); got != http.StatusOK {
		t.Errorf("both proofs: got %d", got)
	}
	if got := call("203.0.113.9:1", ""); got != http.StatusForbidden {
		t.Errorf("allowed address, no assertion: got %d", got)
	}
	if got := call("198.51.100.9:1", good); got != http.StatusForbidden {
		t.Errorf("assertion, blocked address: got %d", got)
	}
}

// The address is the one the edge middleware resolved, not a header the client wrote.
func TestGate_AllowListIgnoresAForgedForwardedFor(t *testing.T) {
	h := allowGate(t, "203.0.113.0/24", nil)
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.Host, req.RemoteAddr = adminHost, "198.51.100.9:1"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", w.Code)
	}
}
