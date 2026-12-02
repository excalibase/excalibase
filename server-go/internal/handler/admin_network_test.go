package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/attackview"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/go-chi/chi/v5"
)

type fakeAttacks struct {
	window attackview.Window
	calls  int
	err    error
}

func (f *fakeAttacks) Report(_ context.Context, window attackview.Window) (*attackview.Report, error) {
	f.calls++
	f.window = window
	if f.err != nil {
		return nil, f.err
	}
	return &attackview.Report{Mode: attackview.ModeCluster, Window: string(window), Databases: []attackview.DatabaseView{}, SharedSources: []attackview.SharedSource{}}, nil
}

func networkRouter(role, scopes string, flags features.Flags, reads AttackReader) http.Handler {
	h := NewAdminNetworkHandler(reads, flags)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: role, Active: true})
			ctx = auth.SetToken(ctx, &domain.AccessToken{Scopes: scopes})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/admin/network", func(r chi.Router) { h.Routes(r) })
	return r
}

func getNetwork(router http.Handler, query string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/network/attacks"+query, nil))
	return w
}

func TestAdminNetwork_WindowComesFromTheEnumOnly(t *testing.T) {
	reads := &fakeAttacks{}
	router := networkRouter("platform_admin", auth.ScopeSession, features.NewStatic(features.AttackView), reads)
	for query, want := range map[string]attackview.Window{"": attackview.Window1h, "?window=1h": attackview.Window1h, "?window=24h": attackview.Window24h} {
		if w := getNetwork(router, query); w.Code != http.StatusOK || reads.window != want {
			t.Errorf("%q = %d window %s, want 200 %s", query, w.Code, reads.window, want)
		}
	}
	before := reads.calls
	for _, bad := range []string{"?window=7d", "?window=", "?window=1h%22%7D", "?window=1h&window=24h", "?window=%7Bjob%3D~%22.%2B%22%7D"} {
		if w := getNetwork(router, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%q = %d, want 400", bad, w.Code)
		}
	}
	if reads.calls != before {
		t.Error("a refused window must not reach the log store")
	}
}

func TestAdminNetwork_NoSourceOrFailureIs503WithAReason(t *testing.T) {
	cases := map[string]error{
		"no data source": attackview.ErrNoDataSource,
		"did not answer": errors.Join(attackview.ErrSourceFailed, errors.New("dial tcp 10.0.0.9:3100: refused")),
	}
	for want, err := range cases {
		w := getNetwork(networkRouter("platform_admin", auth.ScopeSession, features.NewStatic(features.AttackView), &fakeAttacks{err: err}), "")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s", want, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "10.0.0.9") {
			t.Errorf("internal address leaked: %s", w.Body)
		}
	}
}

func TestAdminNetwork_OtherFailureIs500WithoutDetail(t *testing.T) {
	w := getNetwork(networkRouter("platform_admin", auth.ScopeSession, features.NewStatic(features.AttackView), &fakeAttacks{err: errors.New("pq: secret detail")}), "")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestAdminNetwork_OnlyAPlatformAdminSessionWhileTheFlagIsOn(t *testing.T) {
	on, off := features.NewStatic(features.AttackView), features.NewStatic()
	cases := []struct {
		name, role, scopes string
		flags              features.Flags
		want               int
	}{
		{"admin session", "platform_admin", auth.ScopeSession, on, http.StatusOK},
		{"admin session, flag off", "platform_admin", auth.ScopeSession, off, http.StatusNotFound},
		{"customer", "user", auth.ScopeSession, on, http.StatusNotFound},
		{"admin token that is not a session", "platform_admin", "read", on, http.StatusNotFound},
	}
	for _, tc := range cases {
		reads := &fakeAttacks{}
		w := getNetwork(networkRouter(tc.role, tc.scopes, tc.flags, reads), "")
		if w.Code != tc.want {
			t.Errorf("%s = %d, want %d", tc.name, w.Code, tc.want)
		}
		if tc.want != http.StatusOK && reads.calls != 0 {
			t.Errorf("%s reached the log store", tc.name)
		}
	}
}

func TestAdminNetwork_AnswersTheReportAsJSON(t *testing.T) {
	w := getNetwork(networkRouter("platform_admin", auth.ScopeSession, features.NewStatic(features.AttackView), &fakeAttacks{}), "?window=24h")
	var body struct{ Mode, Window string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Mode != "cluster" || body.Window != "24h" {
		t.Errorf("%v %s", err, w.Body)
	}
}
