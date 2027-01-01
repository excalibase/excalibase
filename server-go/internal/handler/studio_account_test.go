package handler

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

const (
	accountPasswordPath = "/api/auth/password"
	accountNewPassword  = "Brand-new-Passphrase-42"
	accountStudioURL    = "https://studio.example.test"
)

type accountFixture struct {
	*mfaFixture
	account *StudioAccountHandler
	changes *memEmailChanges
	mail    *recordingSender
	policy  *fakeEmailPolicy
}

type fakeEmailPolicy struct{ refuse map[string]error }

func (p *fakeEmailPolicy) CheckEmail(_ context.Context, address string) error {
	return p.refuse[strings.ToLower(address)]
}

func newAccountFixture(t *testing.T) *accountFixture {
	t.Helper()
	f := &accountFixture{mfaFixture: newMFAFixture(t), mail: &recordingSender{}, policy: &fakeEmailPolicy{refuse: map[string]error{}}}
	f.changes = newMemEmailChanges(f.us, f.ts)
	mailer := NewStudioAccountMailer(f.mail, accountStudioURL, "Excalibase")
	mailer.run = func(send func()) { send() }
	f.account = NewStudioAccountHandler(f.h.auth, f.h, f.changes, mailer)
	f.account.SetEmailPolicy(f.policy)
	f.account.now = func() time.Time { return f.clock }
	f.r = chi.NewRouter()
	f.r.Use(auth.ExtractAuth(&storeLookup{us: f.us, ts: f.ts}))
	f.r.Route("/api/auth", func(r chi.Router) {
		r.Post("/login", f.h.auth.Login)
		r.With(auth.RequireAuth, auth.RequireSessionCredential).Route("/mfa", func(r chi.Router) {
			r.Post("/enroll", f.h.Enroll)
			r.Post("/enroll/confirm", f.h.ConfirmEnrollment)
		})
		f.account.Routes(r, StudioAccountLimits{SignedIn: []func(http.Handler) http.Handler{auth.RequireAuth, auth.RequireSessionCredential}})
	})
	f.session = f.signIn(t, "mfauser")
	return f
}

// accessKey gives the account a personal access token and returns its raw value.
func (f *accountFixture) accessKey(t *testing.T, userID string) string {
	t.Helper()
	raw := auth.GenerateToken()
	if err := f.ts.CreateToken(context.Background(), &domain.AccessToken{TokenHash: auth.HashToken(raw), UserID: userID, Name: "ci", Scopes: "read,write"}); err != nil {
		t.Fatal(err)
	}
	return raw
}

func (f *accountFixture) alive(token string) bool {
	tok, _ := f.ts.FindByTokenHash(context.Background(), auth.HashToken(token))
	return tok != nil
}

func (f *accountFixture) passwordBody(current, next, code string, revokeKeys bool) string {
	body := `{"currentPassword":"` + current + `","newPassword":"` + next + `"`
	if code != "" {
		body += `,"code":"` + code + `"`
	}
	if revokeKeys {
		body += `,"revokeAccessKeys":true`
	}
	return body + "}"
}

func (f *accountFixture) passwordHash() string {
	user, _ := f.us.FindUserByID(context.Background(), mfaUserID)
	return user.PasswordHash
}

func (f *accountFixture) auditActions() []string {
	var actions []string
	for _, entry := range f.audit.entries {
		actions = append(actions, entry.Action)
	}
	return actions
}

// recordLogs collects what the handler logs during the test.
func recordLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	return &buf
}

func TestChangePassword_WrongCurrentPasswordChangesNothing(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	before := f.passwordHash()
	other := f.signIn(t, "mfauser")
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody("not-the-password", accountNewPassword, "", false))
	if w.Code != http.StatusForbidden {
		t.Fatalf("wrong password: %d %s", w.Code, w.Body.String())
	}
	if f.passwordHash() != before || !f.alive(other) || !f.alive(f.session) || len(f.mail.sent) != 0 {
		t.Fatal("a refused change touched the account")
	}
}

func TestChangePassword_TwoStepOnNeedsTheRightCode(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	secret, _ := f.enrol(t)
	before := f.passwordHash()
	for name, code := range map[string]string{"missing": "", "wrong": "000000"} {
		w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, code, false))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s code: %d %s", name, w.Code, w.Body.String())
		}
	}
	if f.passwordHash() != before {
		t.Fatal("changed without the code")
	}
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, f.code(t, secret), false))
	if w.Code != http.StatusOK {
		t.Fatalf("right code: %d %s", w.Code, w.Body.String())
	}
}

// A typo in the new password is refused before the password or a code is checked.
func TestChangePassword_WeakNewPasswordSpendsNoCheck(t *testing.T) {
	f := newAccountFixture(t)
	checks := 0
	original := verifyPassword
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		checks++
		return original(ctx, password, hash, client)
	}
	t.Cleanup(func() { verifyPassword = original })
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, "short", "", false))
	if w.Code != http.StatusBadRequest || checks != 0 {
		t.Fatalf("weak password: %d %s, %d checks", w.Code, w.Body.String(), checks)
	}
}

func TestChangePassword_AnAccountWithNoPasswordUsesTheResetLink(t *testing.T) {
	f := newAccountFixture(t)
	f.h.SetPasswordless(&fakePasswordless{marked: map[string]bool{mfaUserID: true}})
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody("", accountNewPassword, "", false))
	if w.Code != http.StatusConflict || decodeMFABody(t, w)["code"] != "use_reset_link" {
		t.Fatalf("passwordless: %d %s", w.Code, w.Body.String())
	}
}

func TestChangePassword_EndsEverySessionAndRotatesTheCurrentOne(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	logs := recordLogs(t)
	other := f.signIn(t, "mfauser")
	key := f.accessKey(t, mfaUserID)
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, "", false))
	if w.Code != http.StatusOK {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	body := decodeMFABody(t, w)
	fresh, _ := body["token"].(string)
	if fresh == "" || !f.alive(fresh) || !strings.Contains(w.Header().Get("Set-Cookie"), fresh) {
		t.Fatalf("no fresh session: %s %v", w.Body.String(), w.Header())
	}
	if f.alive(f.session) || f.alive(other) {
		t.Fatal("an old session survived the change")
	}
	if !f.alive(key) || body["accessTokensRevoked"] != float64(0) {
		t.Fatalf("an access key went without being asked: %v", body)
	}
	if w := f.call(http.MethodGet, accountEmailChangePath, f.session, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("the old cookie still works: %d", w.Code)
	}
	if f.login("mfauser").Code == http.StatusOK {
		t.Fatal("the old password still signs in")
	}
	if got := f.auditActions(); len(got) == 0 || got[len(got)-1] != "studio_account.password_change" {
		t.Fatalf("audit %v", got)
	}
	if len(f.mail.sent) != 1 || f.mail.sent[0].To[0] != "mfa@example.test" || !strings.Contains(f.mail.sent[0].Subject, "password was changed") {
		t.Fatalf("mail %+v", f.mail.sent)
	}
	if strings.Contains(logs.String(), accountNewPassword) || strings.Contains(logs.String(), f.password) || strings.Contains(logs.String(), fresh) {
		t.Fatalf("a secret reached the log: %s", logs.String())
	}
}

func TestChangePassword_RevokesAccessKeysWhenAsked(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	key := f.accessKey(t, mfaUserID)
	strangerKey := f.accessKey(t, mfaAdminID)
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, "", true))
	if w.Code != http.StatusOK || decodeMFABody(t, w)["accessTokensRevoked"] != float64(1) {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	if f.alive(key) || !f.alive(strangerKey) {
		t.Fatal("the sweep missed the account's key or touched another account's")
	}
}

func TestChangePassword_AnAccessKeyCannotChangeIt(t *testing.T) {
	f := newAccountFixture(t)
	key := f.accessKey(t, mfaUserID)
	w := f.call(http.MethodPost, accountPasswordPath, key, f.passwordBody(f.password, accountNewPassword, "", false))
	if w.Code != http.StatusForbidden {
		t.Fatalf("an access key: %d %s", w.Code, w.Body.String())
	}
}

// A sweep that fails leaves the person told to change it again, never a quiet success.
func TestChangePassword_SaysSoWhenSessionsCouldNotBeEnded(t *testing.T) {
	cheapPasswords(t)
	f := newAccountFixture(t)
	f.ts.failDelete = true
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, "", false))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "signed out") {
		t.Fatalf("failed sweep: %d %s", w.Code, w.Body.String())
	}
}
