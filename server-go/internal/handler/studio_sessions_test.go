package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/totp"
	"github.com/go-chi/chi/v5"
)

const (
	sessionsPath      = "/api/auth/sessions"
	revokeOthersPath  = "/api/auth/sessions/revoke-others"
	recoveryCodesPath = "/api/auth/mfa/recovery-codes"
	firefoxOnLinux    = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
)

// newAccountSecurityFixture is the MFA fixture with the session list and the recovery-code route mounted
// the way production mounts them: signed-in session only.
func newAccountSecurityFixture(t *testing.T) *mfaFixture {
	t.Helper()
	f := newMFAFixture(t)
	sessions := NewStudioSessionsHandler(f.ts, f.audit)
	r := chi.NewRouter()
	r.Use(auth.ExtractAuth(&storeLookup{us: f.us, ts: f.ts}))
	r.Route("/api/auth", func(r chi.Router) {
		r.Post("/login", f.h.auth.Login)
		r.Post("/login/mfa", f.h.CompleteLogin)
		r.With(auth.RequireAuth, auth.RequireSessionCredential).Route("/mfa", func(r chi.Router) {
			r.Get("/", f.h.Status)
			r.Post("/enroll", f.h.Enroll)
			r.Post("/enroll/confirm", f.h.ConfirmEnrollment)
			r.Post("/recovery-codes", f.h.RegenerateRecoveryCodes)
		})
		r.With(auth.RequireAuth, auth.RequireSessionCredential).Route("/sessions", sessions.Routes)
	})
	f.r = r
	return f
}

type listedSession struct {
	ID      string `json:"id"`
	Method  string `json:"method"`
	Network string `json:"network"`
	Agent   string `json:"agent"`
	Current bool   `json:"current"`
}

func (f *mfaFixture) sessions(t *testing.T, token string) []listedSession {
	t.Helper()
	w := f.call(http.MethodGet, sessionsPath+"/", token, "")
	if w.Code != http.StatusOK {
		t.Fatalf("list sessions: %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Sessions []listedSession `json:"sessions"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Sessions
}

func otherSession(t *testing.T, listed []listedSession) listedSession {
	t.Helper()
	for _, s := range listed {
		if !s.Current {
			return s
		}
	}
	t.Fatalf("no other session in %+v", listed)
	return listedSession{}
}

func TestStudioSessionsListMarksTheCurrentOne(t *testing.T) {
	f := newAccountSecurityFixture(t)
	second := f.signIn(t, "mfauser")
	f.signIn(t, "boss")

	listed := f.sessions(t, f.session)
	if len(listed) != 2 {
		t.Fatalf("want the account's two sessions, got %+v", listed)
	}
	current := 0
	for _, s := range listed {
		if s.ID == "" || s.Method != "login" {
			t.Fatalf("row not filled: %+v", s)
		}
		if s.Current {
			current++
		}
	}
	if current != 1 {
		t.Fatalf("exactly one row is the caller's own: %+v", listed)
	}
	if mine, theirs := f.sessions(t, second), f.sessions(t, f.session); mine[0].Current == theirs[0].Current {
		t.Fatalf("the current mark must follow the caller: %+v vs %+v", mine, theirs)
	}
}

func TestStudioSessionsNeverShowTheTokenOrItsHash(t *testing.T) {
	f := newAccountSecurityFixture(t)
	f.signIn(t, "mfauser")
	w := f.call(http.MethodGet, sessionsPath+"/", f.session, "")
	body := w.Body.String()
	for hash, tok := range f.ts.tokens {
		if strings.Contains(body, hash) || strings.Contains(body, tok.TokenPrefix) {
			t.Fatalf("the list leaked a token hash or prefix: %s", body)
		}
	}
	if strings.Contains(body, f.session) {
		t.Fatal("the list leaked the session secret")
	}
}

func TestStudioSessionRecordsACoarseNetworkAndAgent(t *testing.T) {
	f := newAccountSecurityFixture(t)
	req := httptest.NewRequest(http.MethodPost, routeLogin, strings.NewReader(`{"username":"boss","password":"`+f.password+`"}`))
	req.Header.Set(ReturnSessionTokenHeader, "true")
	req.Header.Set("User-Agent", firefoxOnLinux)
	req.RemoteAddr = "198.51.100.77:4242"
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	token, _ := body["token"].(string)
	listed := f.sessions(t, token)
	if len(listed) != 1 || listed[0].Network != "198.51.100.0/24" || listed[0].Agent != "Firefox on Linux" {
		t.Fatalf("want a /24 and a browser-and-system label, got %+v", listed)
	}
	if strings.Contains(f.call(http.MethodGet, sessionsPath+"/", token, "").Body.String(), "198.51.100.77") {
		t.Fatal("the full address must not be stored or shown")
	}
}

func TestStudioSessionRevokeEndsOnlyThatSession(t *testing.T) {
	f := newAccountSecurityFixture(t)
	second := f.signIn(t, "mfauser")
	target := otherSession(t, f.sessions(t, f.session))

	if w := f.call(http.MethodDelete, sessionsPath+"/"+target.ID, f.session, ""); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	if w := f.call(http.MethodGet, sessionsPath+"/", second, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("the revoked session must stop working: %d", w.Code)
	}
	if got := f.sessions(t, f.session); len(got) != 1 || !got[0].Current {
		t.Fatalf("the caller's own session stays: %+v", got)
	}
	if !hasAudit(f.audit, auditActionSessionRevoke, mfaUserID) {
		t.Fatalf("a revoke is audited: %+v", f.audit.entries)
	}
}

func TestStudioSessionRevokeRefusesAnotherAccountsSession(t *testing.T) {
	f := newAccountSecurityFixture(t)
	boss := f.signIn(t, "boss")
	theirs := f.sessions(t, boss)[0]

	if w := f.call(http.MethodDelete, sessionsPath+"/"+theirs.ID, f.session, ""); w.Code != http.StatusNotFound {
		t.Fatalf("another account's session id must be a 404, got %d", w.Code)
	}
	if w := f.call(http.MethodGet, sessionsPath+"/", boss, ""); w.Code != http.StatusOK {
		t.Fatalf("their session must survive: %d", w.Code)
	}
	if w := f.call(http.MethodDelete, sessionsPath+"/not-a-session", f.session, ""); w.Code != http.StatusNotFound {
		t.Fatalf("an unknown id is a 404, got %d", w.Code)
	}
}

func TestStudioSessionRevokeRefusesTheCurrentSession(t *testing.T) {
	f := newAccountSecurityFixture(t)
	mine := f.sessions(t, f.session)[0]
	if w := f.call(http.MethodDelete, sessionsPath+"/"+mine.ID, f.session, ""); w.Code != http.StatusConflict {
		t.Fatalf("this browser signs out through sign-out, got %d", w.Code)
	}
	if w := f.call(http.MethodGet, sessionsPath+"/", f.session, ""); w.Code != http.StatusOK {
		t.Fatalf("the current session must still work: %d", w.Code)
	}
}

func TestStudioSessionsRevokeOthersKeepsTheCurrentAndAccessTokens(t *testing.T) {
	f := newAccountSecurityFixture(t)
	second := f.signIn(t, "mfauser")
	third := f.signIn(t, "mfauser")
	boss := f.signIn(t, "boss")
	f.ts.tokens["pat-hash"] = &domain.AccessToken{TokenHash: "pat-hash", UserID: mfaUserID, Name: "ci", Scopes: "read,write"}

	w := f.call(http.MethodPost, revokeOthersPath, f.session, "")
	if w.Code != http.StatusOK || decodeMFABody(t, w)["ended"] != float64(2) {
		t.Fatalf("revoke others: %d %s", w.Code, w.Body.String())
	}
	for _, token := range []string{second, third} {
		if w := f.call(http.MethodGet, sessionsPath+"/", token, ""); w.Code != http.StatusUnauthorized {
			t.Fatalf("another session must end: %d", w.Code)
		}
	}
	for _, token := range []string{f.session, boss} {
		if w := f.call(http.MethodGet, sessionsPath+"/", token, ""); w.Code != http.StatusOK {
			t.Fatalf("the current session and other accounts' stay: %d", w.Code)
		}
	}
	if f.ts.tokens["pat-hash"] == nil {
		t.Fatal("access tokens are not sessions and stay")
	}
	if !hasAudit(f.audit, auditActionSessionRevokeOthers, mfaUserID) {
		t.Fatalf("revoke-others is audited: %+v", f.audit.entries)
	}
}

func TestStudioSessionRoutesRefuseAnAccessToken(t *testing.T) {
	f := newAccountSecurityFixture(t)
	f.ts.tokens[auth.HashToken("pat-raw")] = &domain.AccessToken{TokenHash: auth.HashToken("pat-raw"), UserID: mfaUserID, Name: "ci", Scopes: "read,write"}
	for _, call := range [][2]string{{http.MethodGet, sessionsPath + "/"}, {http.MethodPost, revokeOthersPath}} {
		if w := f.call(call[0], call[1], "pat-raw", ""); w.Code != http.StatusForbidden {
			t.Fatalf("%s %s with an access token: %d", call[0], call[1], w.Code)
		}
	}
}

func TestStudioSignInFailsWhenItsSessionCannotBeRecorded(t *testing.T) {
	f := newAccountSecurityFixture(t)
	f.ts.failSave = true
	w := f.login("mfauser")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Header().Get("Set-Cookie"), "excali_session=") {
		t.Fatalf("no session without its listing row: %d %v", w.Code, w.Header())
	}
}

func hasAudit(audit *mockAudit, action, user string) bool {
	for _, e := range audit.entries {
		if e.Action == action && e.UserID == user {
			return true
		}
	}
	return false
}

func TestStudioSessionOpenedByTheSecondStepSaysSo(t *testing.T) {
	f := newAccountSecurityFixture(t)
	secret, _ := f.enrol(t)
	code, _ := totp.Code(secret, f.clock)
	w := f.secondStep(f.passwordStep(t), "code", code)
	token, _ := decodeMFABody(t, w)["token"].(string)
	for _, s := range f.sessions(t, token) {
		if s.Current && s.Method != sessionMethodTwoStep {
			t.Fatalf("want method %q, got %+v", sessionMethodTwoStep, s)
		}
	}
}
