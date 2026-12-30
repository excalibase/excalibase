//go:build integration

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// A sign-in checks a password, then saves what it opens. These pin what happens
// when the password changes in between.

const changedPassword = "Changed-pass-77"

// signingIn is newMailedReset with a password the account can sign in with.
type signingIn struct {
	mailedReset
	password string
	auth     *AuthHandler
}

func newSigningIn(t *testing.T) signingIn {
	t.Helper()
	m := newMailedReset(t)
	password := testutil.FixturePassword("signing-in")
	m.user.PasswordHash = testutil.FixtureVerifiableHash(password)
	if _, err := m.store.DB().ExecContext(context.Background(),
		`UPDATE users SET password_hash = $1, email_verified_at = now() WHERE id = $2`, m.user.PasswordHash, m.user.ID); err != nil {
		t.Fatal(err)
	}
	return signingIn{mailedReset: m, password: password, auth: NewAuthHandler(m.store, m.store)}
}

func (s signingIn) login() *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.auth.Login(w, httptest.NewRequest("POST", "/api/auth/login",
		strings.NewReader(`{"username":"`+s.user.Username+`","password":"`+s.password+`"}`)))
	return w
}

// change asks for a new password as the holder of the given session.
func (s signingIn) change(session *http.Cookie) *httptest.ResponseRecorder {
	account := NewStudioAccountHandler(s.auth, NewStudioMFAHandler(s.store, nil, s.auth), s.store,
		NewStudioAccountMailer(&capturingSender{}, "https://app.example.com", "Excalibase"))
	r := httptest.NewRequest("POST", "/api/auth/password",
		strings.NewReader(`{"currentPassword":"`+s.password+`","newPassword":"`+changedPassword+`"}`))
	r.AddCookie(session)
	w := httptest.NewRecorder()
	auth.ExtractAuth(s.store)(http.HandlerFunc(account.ChangePassword)).ServeHTTP(w, r)
	return w
}

// duringNextCheck runs then once, after the next password check and before its caller goes on.
func duringNextCheck(t *testing.T, then func()) {
	t.Helper()
	original := verifyPassword
	t.Cleanup(func() { verifyPassword = original })
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		verifyPassword = original
		matched, err := original(ctx, password, hash, client)
		then()
		return matched, err
	}
}

func (s signingIn) session(t *testing.T) *http.Cookie {
	t.Helper()
	w := s.login()
	if w.Code != http.StatusOK || len(w.Result().Cookies()) == 0 {
		t.Fatalf("sign in: %d %s", w.Code, w.Body.String())
	}
	return w.Result().Cookies()[0]
}

func TestPasswordChange_ASignInCheckedBeforeAResetOpensNoSession(t *testing.T) {
	s := newSigningIn(t)
	duringNextCheck(t, func() {
		if w := s.confirm(); w.Code != http.StatusOK {
			t.Errorf("reset: %d %s", w.Code, w.Body.String())
		}
	})
	if w := s.login(); w.Code == http.StatusOK {
		t.Fatal("the sign-in with the replaced password went through")
	}
	if n := s.tokens(t); n != 0 {
		t.Fatalf("%d sessions left", n)
	}
}

func TestPasswordChange_ASignInCheckedBeforeAChangeOpensNoSession(t *testing.T) {
	s := newSigningIn(t)
	session := s.session(t)
	duringNextCheck(t, func() {
		if w := s.change(session); w.Code != http.StatusOK {
			t.Errorf("change: %d %s", w.Code, w.Body.String())
		}
	})
	if w := s.login(); w.Code == http.StatusOK {
		t.Fatal("the sign-in with the replaced password went through")
	}
	// The one the change gave its own browser.
	if n := s.tokens(t); n != 1 {
		t.Fatalf("%d sessions, want only the one of the change", n)
	}
}

func TestPasswordChange_AChangeOvertakenByAResetWritesNothing(t *testing.T) {
	s := newSigningIn(t)
	session := s.session(t)
	var afterReset string
	duringNextCheck(t, func() {
		if w := s.confirm(); w.Code != http.StatusOK {
			t.Errorf("reset: %d %s", w.Code, w.Body.String())
		}
		afterReset = s.passwordHash(t)
	})
	if w := s.change(session); w.Code != http.StatusUnauthorized {
		t.Fatalf("change: %d %s", w.Code, w.Body.String())
	}
	if s.passwordHash(t) != afterReset {
		t.Fatal("the change replaced the password of the reset")
	}
}

// A two-step sign-in waits for its code; a new password ends the wait.
func TestPasswordChange_ATwoStepSignInHalfDoneEnds(t *testing.T) {
	for name, renew := range map[string]func(*testing.T, signingIn){
		"reset": func(t *testing.T, s signingIn) {
			if w := s.confirm(); w.Code != http.StatusOK {
				t.Fatalf("reset: %d %s", w.Code, w.Body.String())
			}
		},
		"change": func(t *testing.T, s signingIn) {
			if w := s.change(s.session(t)); w.Code != http.StatusOK {
				t.Fatalf("change: %d %s", w.Code, w.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSigningIn(t)
			before := auth.Stamp(context.Background(), s.account(t))
			if err := s.store.CreateStudioMFAChallenge(before, "half-done", s.user.ID, time.Now().Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			renew(t, s)
			if user, err := s.store.StudioMFAChallengeUser(context.Background(), "half-done", time.Now()); err == nil && user != "" {
				t.Fatal("the half done sign-in is still open")
			}
			// Nor can one checked before the new password start to wait now.
			err := s.store.CreateStudioMFAChallenge(before, "too-late", s.user.ID, time.Now().Add(time.Minute))
			if err != credgen.ErrStale {
				t.Fatalf("a new wait: %v, want it refused", err)
			}
		})
	}
}
