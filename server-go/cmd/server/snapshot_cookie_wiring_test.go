package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

const (
	snapshotAdminID  = "owner-a"
	snapshotExport   = "/api/provision/" + matrixProjectA + "/snapshot/export"
	snapshotStudio   = "https://studio.example.test"
	crossOriginReply = "cross-origin request refused"
)

// snapshotCookieRouter is the production router with a project admin whose
// session token is the returned value, sent as the Studio cookie.
func snapshotCookieRouter(t *testing.T) (http.Handler, string) {
	t.Helper()
	raw := testutil.FixtureToken("snapshot-admin")
	router, _, _, _ := buildMatrixPlatform(t, config.AppConfig{DeploymentMode: "selfhosted", StudioURL: snapshotStudio}, func(deps *handlerDeps, platform *fakePlatform) {
		deps.trustedOrigins = []string{snapshotStudio}
		platform.AddMember(matrixOrgA, snapshotAdminID, domain.OrgRoleAdmin)
		platform.Users[snapshotAdminID] = &domain.User{ID: snapshotAdminID, Role: "user", Active: true}
		hash := auth.HashToken(raw)
		platform.ByHash[hash] = &domain.AccessToken{TokenHash: hash, UserID: snapshotAdminID, Scopes: auth.ScopeSession}
	})
	return router, raw
}

func cookieExport(router http.Handler, cookie string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, snapshotExport, nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestTheSnapshotRouteRefusesACookieGetFromAnUntrustedPage(t *testing.T) {
	router, cookie := snapshotCookieRouter(t)
	for name, headers := range map[string]map[string]string{
		"an img on a sibling app":       {"Sec-Fetch-Dest": "image", "Referer": "https://app.apps.example.test/"},
		"a navigation from a sibling":   {"Sec-Fetch-Dest": "document", "Referer": "https://app.apps.example.test/"},
		"a navigation naming no page":   {"Sec-Fetch-Dest": "document"},
		"a fetch naming no page":        {"Sec-Fetch-Dest": "empty"},
		"a fetch with a foreign origin": {"Origin": "https://app.apps.example.test"},
	} {
		w := cookieExport(router, cookie, headers)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), crossOriginReply) {
			t.Errorf("%s: got %d %q, want the cross-origin refusal", name, w.Code, w.Body.String())
		}
	}
}

func TestTheSnapshotRouteLetsStudioDownloadWithItsCookie(t *testing.T) {
	router, cookie := snapshotCookieRouter(t)
	// Studio's link is a top-level navigation; the browser sends its origin as Referer.
	w := cookieExport(router, cookie, map[string]string{"Sec-Fetch-Dest": "document", "Referer": snapshotStudio + "/"})
	if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
		t.Errorf("Studio's download was refused: %d %q", w.Code, w.Body.String())
	}
}

func cookieFormExport(router http.Handler, cookie, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, snapshotExport, strings.NewReader("format=custom"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: cookie})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

// Studio's download button is a form post, which always carries Origin.
func TestStudioDownloadsASnapshotWithAFormPostAndASiblingAppCannot(t *testing.T) {
	router, cookie := snapshotCookieRouter(t)
	if w := cookieFormExport(router, cookie, snapshotStudio); w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
		t.Errorf("Studio's form post was refused: %d %q", w.Code, w.Body.String())
	}
	if w := cookieFormExport(router, cookie, "https://app.apps.example.test"); w.Code != http.StatusForbidden {
		t.Errorf("a sibling app's form post got %d, want 403", w.Code)
	}
}
