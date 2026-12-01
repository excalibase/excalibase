package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/banner"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

type fakeNotices struct {
	created []banner.Input
	actor   banner.Actor
	ended   []string
	active  *banner.Notice
	err     error
}

func (f *fakeNotices) Create(_ context.Context, actor banner.Actor, in banner.Input) (banner.Notice, error) {
	if f.err != nil {
		return banner.Notice{}, f.err
	}
	f.created, f.actor = append(f.created, in), actor
	return banner.Notice{ID: "n1", Text: in.Text, Level: in.Level, CreatedBy: actor.ID}, nil
}
func (f *fakeNotices) End(_ context.Context, _ banner.Actor, id string) error {
	f.ended = append(f.ended, id)
	return f.err
}
func (f *fakeNotices) Recent(context.Context) ([]banner.Notice, error) {
	return []banner.Notice{{ID: "n1", Text: "t", CreatedBy: "boss"}}, f.err
}
func (f *fakeNotices) Active(context.Context) (*banner.Notice, error) { return f.active, f.err }

// noticeRouter mounts the admin routes the way main does (inside the console) and the read route.
func noticeRouter(user *domain.User, token *domain.AccessToken, svc NoticeService) http.Handler {
	notices := NewNoticeHandler(svc)
	console := NewAdminConsoleHandler(&fakeConsole{}, &fakeSuspender{})
	console.SetNotices(notices)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := req.Context()
			if user != nil {
				ctx = auth.SetUser(ctx, user)
			}
			if token != nil {
				ctx = auth.SetToken(ctx, token)
			}
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/admin", func(r chi.Router) { console.Routes(r) })
	r.Route("/api/notices", func(r chi.Router) { r.Use(auth.RequireAuth); notices.ReadRoutes(r) })
	return r
}

var (
	noticeSession = &domain.AccessToken{Scopes: auth.ScopeSession}
	noticePAT     = &domain.AccessToken{Scopes: "read"}
	postBody      = `{"text":"Known issue","level":"warning","endsAt":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`
)

func TestNoticeAdminRoutesAuthzMatrix(t *testing.T) {
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/api/admin/console/notices", ""},
		{http.MethodPost, "/api/admin/console/notices", postBody},
		{http.MethodPost, "/api/admin/console/notices/n1/end", ""},
	}
	cases := []struct {
		name  string
		user  *domain.User
		token *domain.AccessToken
		want  int
	}{
		{"anonymous", nil, nil, http.StatusForbidden},
		{"developer", &domain.User{ID: "dev", Role: "user", Active: true}, noticeSession, http.StatusForbidden},
		{"operator", &domain.User{ID: "op", Role: "platform_operator", Active: true}, noticeSession, http.StatusForbidden},
		{"viewer", &domain.User{ID: "v", Role: "platform_viewer", Active: true}, noticeSession, http.StatusForbidden},
		{"admin on an access token", &domain.User{ID: "boss", Role: "platform_admin", Active: true}, noticePAT, http.StatusForbidden},
		{"admin on a session", &domain.User{ID: "boss", Role: "platform_admin", Active: true}, noticeSession, http.StatusOK},
	}
	for _, c := range cases {
		for _, route := range routes {
			svc := &fakeNotices{}
			w := consoleCall(noticeRouter(c.user, c.token, svc), route.method, route.path, route.body)
			ok := w.Code == c.want || (c.want == http.StatusOK && w.Code == http.StatusCreated && route.method == http.MethodPost && route.body != "")
			if !ok {
				t.Errorf("%s: %s %s = %d, want %d (%s)", c.name, route.method, route.path, w.Code, c.want, w.Body.String())
			}
			if c.want == http.StatusForbidden && (len(svc.created) > 0 || len(svc.ended) > 0) {
				t.Errorf("%s: %s %s reached the service", c.name, route.method, route.path)
			}
		}
	}
}

func TestNoticeCreatePassesActorAndFields(t *testing.T) {
	svc := &fakeNotices{}
	router := noticeRouter(&domain.User{ID: "boss", Role: "platform_admin", Active: true}, noticeSession, svc)
	w := consoleCall(router, http.MethodPost, "/api/admin/console/notices", postBody)
	if w.Code != http.StatusCreated {
		t.Fatalf("code %d: %s", w.Code, w.Body.String())
	}
	if len(svc.created) != 1 || svc.created[0].Text != "Known issue" || svc.created[0].Level != banner.LevelWarning || svc.actor.ID != "boss" {
		t.Fatalf("service got %+v by %+v", svc.created, svc.actor)
	}
}

func TestNoticeCreateRefusesBadBodies(t *testing.T) {
	router := noticeRouter(&domain.User{ID: "boss", Role: "platform_admin", Active: true}, noticeSession, &fakeNotices{})
	bodies := map[string]string{
		"not json":       `nope`,
		"unknown field":  `{"text":"x","level":"info","endsAt":"2099-01-01T00:00:00Z","createdBy":"someone"}`,
		"bad time":       `{"text":"x","level":"info","endsAt":"tomorrow"}`,
		"trailing value": postBody + postBody,
		"huge":           `{"text":"` + strings.Repeat("a", 10000) + `"}`,
	}
	for name, body := range bodies {
		if w := consoleCall(router, http.MethodPost, "/api/admin/console/notices", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, w.Code)
		}
	}
}

func TestNoticeFailuresMapToStatuses(t *testing.T) {
	admin := &domain.User{ID: "boss", Role: "platform_admin", Active: true}
	invalid := noticeRouter(admin, noticeSession, &fakeNotices{err: banner.ErrInvalid})
	if w := consoleCall(invalid, http.MethodPost, "/api/admin/console/notices", postBody); w.Code != http.StatusBadRequest {
		t.Errorf("invalid = %d", w.Code)
	}
	missing := noticeRouter(admin, noticeSession, &fakeNotices{err: banner.ErrNotFound})
	if w := consoleCall(missing, http.MethodPost, "/api/admin/console/notices/n9/end", ""); w.Code != http.StatusNotFound {
		t.Errorf("not found = %d", w.Code)
	}
	broken := noticeRouter(admin, noticeSession, &fakeNotices{err: context.DeadlineExceeded})
	w := consoleCall(broken, http.MethodPost, "/api/admin/console/notices", postBody)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "deadline") {
		t.Errorf("internal = %d %s", w.Code, w.Body.String())
	}
}

func TestNoticeReadNeedsASignedInUser(t *testing.T) {
	anonymous := noticeRouter(nil, nil, &fakeNotices{})
	if w := consoleCall(anonymous, http.MethodGet, "/api/notices/active", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", w.Code)
	}
}

func TestNoticeReadShowsOnlyThePublicFields(t *testing.T) {
	active := &banner.Notice{ID: "n1", Text: "Maintenance", Level: banner.LevelInfo, Link: "https://s.test", EndsAt: time.Now().Add(time.Hour), CreatedBy: "secret-admin-id", StartsAt: time.Now()}
	router := noticeRouter(&domain.User{ID: "dev", Role: "user", Active: true}, noticeSession, &fakeNotices{active: active})
	w := consoleCall(router, http.MethodGet, "/api/notices/active", "")
	if w.Code != http.StatusOK {
		t.Fatalf("code %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "secret-admin-id") || strings.Contains(w.Body.String(), "createdBy") || strings.Contains(w.Body.String(), "startsAt") {
		t.Fatalf("internal fields leaked: %s", w.Body.String())
	}
	var got struct {
		Notice map[string]any `json:"notice"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Notice["id"] != "n1" || got.Notice["text"] != "Maintenance" {
		t.Fatalf("body %s", w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Fatalf("Cache-Control %q must be private", cc)
	}
}

func TestNoticeReadWithNoneIsNull(t *testing.T) {
	router := noticeRouter(&domain.User{ID: "dev", Role: "user", Active: true}, noticeSession, &fakeNotices{})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/notices/active", nil))
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"notice":null}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}
