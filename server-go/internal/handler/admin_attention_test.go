package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

type fakeAttentionReader struct{ got adminconsole.AttentionQuery }

func (f *fakeAttentionReader) ListSuspended(_ context.Context, q adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.SuspendedBrief], error) {
	f.got = q
	return adminconsole.CursorPage[adminconsole.SuspendedBrief]{Items: []adminconsole.SuspendedBrief{{UserID: "u1"}}, Total: 1}, nil
}

func (f *fakeAttentionReader) ListFailedProjects(_ context.Context, q adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.ProjectBrief], error) {
	f.got = q
	return adminconsole.CursorPage[adminconsole.ProjectBrief]{Items: []adminconsole.ProjectBrief{}}, nil
}

func (f *fakeAttentionReader) ListStuckContainers(_ context.Context, q adminconsole.AttentionQuery) (adminconsole.CursorPage[adminconsole.StuckContainerBrief], error) {
	f.got = q
	return adminconsole.CursorPage[adminconsole.StuckContainerBrief]{Items: []adminconsole.StuckContainerBrief{{ContainerID: "prj-aaaaaaaaaaaa", OrgID: "o1", OrgName: "Acme"}}, Total: 1}, nil
}

var attentionPaths = []string{"/api/admin/attention/suspensions", "/api/admin/attention/failed-projects", "/api/admin/attention/stuck-containers"}

func TestAdminAttention_StuckContainersNameTheOrgTheyBlock(t *testing.T) {
	router := attentionRouter("platform_admin", auth.ScopeSession, &fakeAttentionReader{})
	w := attentionGet(router, "/api/admin/attention/stuck-containers")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"orgName":"Acme"`) || !strings.Contains(w.Body.String(), `"containerId":"prj-aaaaaaaaaaaa"`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func attentionUser(role, scopes string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: role, Active: true})
			ctx = auth.SetToken(ctx, &domain.AccessToken{Scopes: scopes})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	}
}

func attentionRouter(role, scopes string, reader adminconsole.AttentionReader) http.Handler {
	h := NewAdminAttentionHandler(adminconsole.NewAttention(reader))
	r := chi.NewRouter()
	r.Use(attentionUser(role, scopes))
	r.Route("/api/admin/attention", func(r chi.Router) { h.Routes(r) })
	return r
}

func attentionGet(router http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, strings.NewReader("")))
	return w
}

func TestAdminAttention_SameGateAsTheConsole(t *testing.T) {
	for _, role := range []string{"platform_operator", "platform_viewer", "user"} {
		router := attentionRouter(role, auth.ScopeSession, &fakeAttentionReader{})
		for _, path := range attentionPaths {
			if w := attentionGet(router, path); w.Code != http.StatusForbidden {
				t.Errorf("%s as %s = %d, want 403", path, role, w.Code)
			}
		}
	}
	token := attentionRouter("platform_admin", auth.ScopeRead, &fakeAttentionReader{})
	admin := attentionRouter("platform_admin", auth.ScopeSession, &fakeAttentionReader{})
	for _, path := range attentionPaths {
		if w := attentionGet(token, path); w.Code != http.StatusForbidden {
			t.Errorf("%s with an access token = %d, want 403", path, w.Code)
		}
		if w := attentionGet(admin, path); w.Code != http.StatusOK {
			t.Errorf("%s as platform_admin = %d: %s", path, w.Code, w.Body.String())
		}
	}
}

func TestAdminAttention_LimitIsCappedAndABadRequestIs400(t *testing.T) {
	reader := &fakeAttentionReader{}
	router := attentionRouter("platform_admin", auth.ScopeSession, reader)
	attentionGet(router, "/api/admin/attention/suspensions?limit=500")
	if reader.got.Limit != adminconsole.MaxAttentionPage {
		t.Fatalf("limit = %d, want the cap %d", reader.got.Limit, adminconsole.MaxAttentionPage)
	}
	for _, bad := range []string{"?cursor=garbage!", "?limit=abc", "?limit=-1"} {
		for _, path := range attentionPaths {
			if w := attentionGet(router, path+bad); w.Code != http.StatusBadRequest {
				t.Errorf("%s%s = %d, want 400", path, bad, w.Code)
			}
		}
	}
}

type fakeStuckAccounts struct{}

func (fakeStuckAccounts) StuckAccountDeletions(context.Context) ([]adminconsole.StuckAccountBrief, error) {
	return []adminconsole.StuckAccountBrief{{UserID: "u-1", Email: "a@example.test", DeleteNow: true, Phase: "deadline_near", DaysLeft: 2,
		Blockers: []adminconsole.StuckBlockerBrief{{Kind: "project", ProjectID: "prj-1", ProjectName: "Shop", OrgName: "Mine", Reason: "removal failed: boom"}}}}, nil
}

func stuckAccountsRouter(role, scopes string, wired bool) http.Handler {
	h := NewAdminAttentionHandler(adminconsole.NewAttention(&fakeAttentionReader{}))
	if wired {
		h.WithStuckAccounts(fakeStuckAccounts{})
	}
	r := chi.NewRouter()
	r.Use(attentionUser(role, scopes))
	r.Route("/api/admin/attention", func(r chi.Router) { h.Routes(r) })
	return r
}

const stuckAccountsPath = "/api/admin/attention/stuck-account-deletions"

func TestAdminAttention_StuckAccountDeletionsListTheBlocker(t *testing.T) {
	w := attentionGet(stuckAccountsRouter("platform_admin", auth.ScopeSession, true), stuckAccountsPath)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `"projectName":"Shop"`) || !strings.Contains(body, `"reason":"removal failed: boom"`) ||
		!strings.Contains(body, `"phase":"deadline_near"`) || !strings.Contains(body, `"total":1`) {
		t.Fatalf("%d %s", w.Code, body)
	}
}

func TestAdminAttention_StuckAccountDeletionsKeepTheConsoleGate(t *testing.T) {
	for _, role := range []string{"platform_operator", "platform_viewer", "user"} {
		if w := attentionGet(stuckAccountsRouter(role, auth.ScopeSession, true), stuckAccountsPath); w.Code != http.StatusForbidden {
			t.Errorf("as %s = %d, want 403", role, w.Code)
		}
	}
	if w := attentionGet(stuckAccountsRouter("platform_admin", auth.ScopeRead, true), stuckAccountsPath); w.Code != http.StatusForbidden {
		t.Errorf("with an access token = %d, want 403", w.Code)
	}
}

func TestAdminAttention_StuckAccountDeletionsAreNotMountedWithoutASource(t *testing.T) {
	if w := attentionGet(stuckAccountsRouter("platform_admin", auth.ScopeSession, false), stuckAccountsPath); w.Code != http.StatusNotFound {
		t.Fatalf("%d, want 404 while no source is wired", w.Code)
	}
}

func TestAdminAttention_StuckAccountDeletionsRefuseABadCursorAndLimit(t *testing.T) {
	router := stuckAccountsRouter("platform_admin", auth.ScopeSession, true)
	for _, bad := range []string{"?cursor=garbage!", "?limit=abc", "?limit=-1"} {
		if w := attentionGet(router, stuckAccountsPath+bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", bad, w.Code)
		}
	}
}
