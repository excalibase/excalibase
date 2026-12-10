package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/studiooauth"
)

const (
	testAdminHostName = "admin.example.com"
	testAdminOrigin   = "https://admin.example.com"
)

func adminHarness(t *testing.T) *oauthHarness {
	t.Helper()
	h := newOAuthHarness(t, false)
	h.oauth.SetAdminHost(testAdminHostName)
	return h
}

func (h *oauthHarness) requestOn(host, path, browserState string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Host = host
	if browserState != "" {
		req.AddCookie(&http.Cookie{Name: auth.CookieName(oauthStateCookie), Value: browserState})
	}
	w := httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	return w
}

const (
	githubStartPath    = "/api/auth/oauth/github/start"
	githubCallbackPath = "/api/auth/oauth/github/callback?code=c&state=st4te"
)

func TestAStartOnTheAdminHostAsksForTheAdminSurface(t *testing.T) {
	h := adminHarness(t)
	w := h.requestOn(testAdminHostName+":443", githubStartPath, "")
	if redirectedTo(t, w).Host != "provider.example" {
		t.Fatalf("not sent to the provider: %s", w.Header().Get("Location"))
	}
	if len(h.signIn.startSurfaces) != 1 || h.signIn.startSurfaces[0] != studiooauth.SurfaceAdmin {
		t.Fatalf("surfaces %v", h.signIn.startSurfaces)
	}
}

func TestAStartOnTheAppHostAsksForTheStudioSurface(t *testing.T) {
	h := adminHarness(t)
	h.requestOn("studio.example.com", githubStartPath, "")
	if len(h.signIn.startSurfaces) != 1 || h.signIn.startSurfaces[0] != studiooauth.SurfaceStudio {
		t.Fatalf("surfaces %v", h.signIn.startSurfaces)
	}
}

func TestAnAdminHostNamedByNothingIsNotTreatedAsAdmin(t *testing.T) {
	h := newOAuthHarness(t, false)
	h.requestOn(testAdminHostName, githubStartPath, "")
	if len(h.signIn.startSurfaces) != 1 || h.signIn.startSurfaces[0] != studiooauth.SurfaceStudio {
		t.Fatalf("surfaces %v", h.signIn.startSurfaces)
	}
}

func TestAnAdminSignInFinishesOnTheAdminHost(t *testing.T) {
	h := adminHarness(t)
	h.signIn.finishSurface = studiooauth.SurfaceAdmin
	w := h.requestOn(testAdminHostName, githubCallbackPath, "st4te")
	loc := redirectedTo(t, w)
	if loc.Scheme+"://"+loc.Host != testAdminOrigin || loc.Path != "/oauth/complete" || sessionCookie(w) == nil {
		t.Fatalf("finished at %s", loc)
	}
}

func TestAStudioSignInFinishesOnTheStudioHost(t *testing.T) {
	h := adminHarness(t)
	w := h.requestOn("studio.example.com", githubCallbackPath, "st4te")
	loc := redirectedTo(t, w)
	if loc.Scheme+"://"+loc.Host != testStudioURL || loc.Path != "/oauth/complete" || sessionCookie(w) == nil {
		t.Fatalf("finished at %s", loc)
	}
}

// The state says where the sign-in may finish; the host the callback arrives on must agree,
// so a callback replayed on the other host opens no session.
func TestACallbackOnTheOtherHostThanTheStateNamesIsRefused(t *testing.T) {
	cases := map[string]struct {
		host    string
		surface studiooauth.Surface
		origin  string
	}{
		"admin state on the app host": {"studio.example.com", studiooauth.SurfaceAdmin, testStudioURL},
		"app state on the admin host": {testAdminHostName, studiooauth.SurfaceStudio, testAdminOrigin},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := adminHarness(t)
			h.signIn.finishSurface = tc.surface
			w := h.requestOn(tc.host, githubCallbackPath, "st4te")
			loc := redirectedTo(t, w)
			if loc.Scheme+"://"+loc.Host != tc.origin || loc.Path != "/login" || loc.Query().Get("oauth_error") != "state" || sessionCookie(w) != nil {
				t.Fatalf("got %s with a session %v", loc, sessionCookie(w) != nil)
			}
		})
	}
}

func TestAForgedSurfaceInTheStoredStateIsRefused(t *testing.T) {
	h := adminHarness(t)
	h.signIn.finishSurface = "https://evil.example"
	w := h.requestOn(testAdminHostName, githubCallbackPath, "st4te")
	loc := redirectedTo(t, w)
	if loc.Host != testAdminHostName || loc.Query().Get("oauth_error") != "state" || sessionCookie(w) != nil {
		t.Fatalf("got %s", loc)
	}
}

func TestAdminSignInRefusalsStayOnTheAdminHost(t *testing.T) {
	cases := map[string]struct {
		err    error
		reason string
	}{
		"no admin GitHub app": {studiooauth.ErrAdminGitHubNotConfigured, "admin_github_not_configured"},
		"admin host off":      {studiooauth.ErrSurfaceNotConfigured, "unavailable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := adminHarness(t)
			h.signIn.startErr = tc.err
			w := h.requestOn(testAdminHostName, githubStartPath, "")
			loc := redirectedTo(t, w)
			if loc.Host != testAdminHostName || loc.Path != "/login" || loc.Query().Get("oauth_error") != tc.reason {
				t.Fatalf("got %s", loc)
			}
			if cookie := setCookies(w)["__Host-"+oauthStateCookie]; len(cookie) != 0 {
				t.Fatalf("a refused start set a state cookie")
			}
		})
	}
}

func TestTheProvidersOfferedFollowTheHost(t *testing.T) {
	h := adminHarness(t)
	for host, want := range map[string]string{testAdminHostName: `{"providers":["google"]}`, "studio.example.com": `{"providers":["google","github"]}`} {
		w := h.requestOn(host, "/api/auth/oauth/providers", "")
		if w.Code != http.StatusOK || trimNewline(w.Body.String()) != want {
			t.Errorf("%s: %d %q", host, w.Code, w.Body.String())
		}
	}
}

func trimNewline(s string) string {
	for len(s) > 0 && s[len(s)-1] == '\n' {
		s = s[:len(s)-1]
	}
	return s
}
