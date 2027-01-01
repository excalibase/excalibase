package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/totp"
)

func (f *mfaFixture) reauth(proof FreshAuthProof) error {
	return f.reauthFrom("203.0.113.9", proof)
}

func (f *mfaFixture) reauthFrom(address string, proof FreshAuthProof) error {
	_, err := f.reauthMethod(address, proof)
	return err
}

func (f *mfaFixture) reauthMethod(address string, proof FreshAuthProof) (bool, error) {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/ssh-keys/", nil)
	req.RemoteAddr = address + ":4000"
	return f.h.Reauthenticate(req, f.us.users[mfaUserID], proof)
}

type fakePasswordless struct {
	marked map[string]bool
	err    error
}

func (p *fakePasswordless) StudioPasswordless(_ context.Context, userID string) (bool, error) {
	return p.marked[userID], p.err
}

// An account marked as having no password cannot be asked for one: it is
// proved by its second step when on, and the caller must confirm by mail.
func TestReauthenticate_AnAccountWithNoPasswordConfirmsByEmail(t *testing.T) {
	f := newMFAFixture(t)
	f.h.SetPasswordless(&fakePasswordless{marked: map[string]bool{mfaUserID: true}})
	checks := 0
	original := verifyPassword
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		checks++
		return original(ctx, password, hash, client)
	}
	t.Cleanup(func() { verifyPassword = original })

	byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{})
	if err != nil || !byEmail {
		t.Fatalf("no password: byEmail %v, %v", byEmail, err)
	}
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{Password: "anything"}); err != nil || !byEmail || checks != 0 {
		t.Fatalf("a password sent anyway: byEmail %v, %v, %d checks", byEmail, err, checks)
	}
	if got, err := f.h.ConfirmsByEmail(context.Background(), mfaUserID); err != nil || !got {
		t.Fatalf("ConfirmsByEmail = %v, %v", got, err)
	}

	secret, _ := f.enrol(t)
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{}); !errors.Is(err, errMFACode) || byEmail {
		t.Fatalf("two-step on and no code: byEmail %v, %v", byEmail, err)
	}
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{Code: "000000"}); !errors.Is(err, errMFACode) || byEmail {
		t.Fatalf("two-step on and a wrong code: byEmail %v, %v", byEmail, err)
	}
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{Code: f.code(t, secret)}); err != nil || !byEmail {
		t.Fatalf("two-step on and the right code: byEmail %v, %v", byEmail, err)
	}
}

func TestReauthenticate_AnAccountWithAPasswordNeverConfirmsByEmail(t *testing.T) {
	f := newMFAFixture(t)
	marks := &fakePasswordless{marked: map[string]bool{"someone-else": true}}
	f.h.SetPasswordless(marks)
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{}); !errors.Is(err, errMFAPassword) || byEmail {
		t.Fatalf("no password: byEmail %v, %v", byEmail, err)
	}
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{Password: f.password}); err != nil || byEmail {
		t.Fatalf("right password: byEmail %v, %v", byEmail, err)
	}
	if got, err := f.h.ConfirmsByEmail(context.Background(), mfaUserID); err != nil || got {
		t.Fatalf("ConfirmsByEmail = %v, %v", got, err)
	}
	marks.err = errors.New("db down")
	if byEmail, err := f.reauthMethod("203.0.113.9", FreshAuthProof{Password: f.password}); err == nil || byEmail {
		t.Fatalf("the mark could not be read: byEmail %v, %v", byEmail, err)
	}
	f.h.SetPasswordless(nil)
	if got, err := f.h.ConfirmsByEmail(context.Background(), mfaUserID); err != nil || got {
		t.Fatalf("with no mark reader: %v, %v", got, err)
	}
}

func (f *mfaFixture) code(t *testing.T, secret string) string {
	t.Helper()
	code, err := totp.Code(secret, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestReauthenticate_WithoutTwoStepThePasswordIsEnough(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	if err := f.reauth(FreshAuthProof{Password: f.password}); err != nil {
		t.Fatalf("right password: %v", err)
	}
	for name, password := range map[string]string{"wrong": "not-the-password", "empty": ""} {
		if err := f.reauth(FreshAuthProof{Password: password}); !errors.Is(err, errMFAPassword) {
			t.Errorf("%s password: %v", name, err)
		}
	}
}

// A session alone is never enough, and a code alone is not either.
func TestReauthenticate_WithTwoStepNeedsThePasswordAndACode(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	if err := f.reauth(FreshAuthProof{Password: f.password}); !errors.Is(err, errMFACode) {
		t.Fatalf("no code: %v", err)
	}
	if err := f.reauth(FreshAuthProof{Password: f.password, Code: "000000"}); !errors.Is(err, errMFACode) {
		t.Fatalf("wrong code: %v", err)
	}
	if err := f.reauth(FreshAuthProof{Code: f.code(t, secret)}); !errors.Is(err, errMFAPassword) {
		t.Fatalf("a code with no password: %v", err)
	}
	if err := f.reauth(FreshAuthProof{Password: "not-the-password", Code: f.code(t, secret)}); !errors.Is(err, errMFAPassword) {
		t.Fatalf("a code with the wrong password: %v", err)
	}
	if err := f.reauth(FreshAuthProof{Password: f.password, Code: f.code(t, secret)}); err != nil {
		t.Fatalf("password and code (the wrong password must not have spent the code): %v", err)
	}
	if err := f.reauth(FreshAuthProof{Password: f.password, Code: f.code(t, secret)}); !errors.Is(err, errMFACode) {
		t.Fatalf("a replayed code: %v", err)
	}
}

func TestReauthenticate_ARecoveryCodeWorksOnce(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	_, recovery := f.enrol(t)
	if err := f.reauth(FreshAuthProof{Password: f.password, RecoveryCode: recovery[0]}); err != nil {
		t.Fatalf("recovery code: %v", err)
	}
	if err := f.reauth(FreshAuthProof{Password: f.password, RecoveryCode: recovery[0]}); !errors.Is(err, errMFACode) {
		t.Fatalf("the same recovery code again: %v", err)
	}
}

func TestReauthenticate_FailsClosed(t *testing.T) {
	cheapPasswords(t)
	t.Run("a sealed vault refuses before the password is counted", func(t *testing.T) {
		f := newMFAFixture(t)
		secret, _ := f.enrol(t)
		f.vault.sealed = true
		if err := f.reauth(FreshAuthProof{Password: f.password, Code: f.code(t, secret)}); !errors.Is(err, errMFAVault) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a store that cannot say whether two-step is on", func(t *testing.T) {
		f := newMFAFixture(t)
		f.store.failNext = errors.New("db down")
		if err := f.reauth(FreshAuthProof{Password: f.password}); err == nil {
			t.Fatal("the password alone passed while two-step could not be read")
		}
	})
	t.Run("an account that signs in only through a provider", func(t *testing.T) {
		f := newMFAFixture(t)
		hash, err := unusablePasswordHash(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		f.us.users[mfaUserID].PasswordHash = hash
		if err := f.reauth(FreshAuthProof{Password: f.password}); !errors.Is(err, errMFAPassword) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestReauthenticate_WrongPasswordsLockLikeSignIn(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	var last error
	for n := 0; n < defaultLoginAttempts+1; n++ {
		last = f.reauth(FreshAuthProof{Password: "not-the-password"})
	}
	if !errors.Is(last, errMFALocked) {
		t.Fatalf("after %d wrong passwords: %v", defaultLoginAttempts+1, last)
	}
	if err := f.reauth(FreshAuthProof{Password: f.password}); !errors.Is(err, errMFALocked) {
		t.Fatalf("the right password while locked: %v", err)
	}
}

// A stolen session that changes address for every guess gets no fresh budget:
// the account's own cap, the one sign-in counts, stops it.
func TestReauthenticate_WrongPasswordsFromManyAddressesHitTheAccountCap(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	const accountCap = 30
	f.h.auth.SetAccountFailureCap(accountCap)
	var waited time.Duration
	f.h.auth.SetLoginSleep(func(_ context.Context, delay time.Duration) error { waited += delay; return nil })
	for n := 0; n < accountCap; n++ {
		if err := f.reauthFrom(fmt.Sprintf("198.51.%d.7", n), FreshAuthProof{Password: "not-the-password"}); !errors.Is(err, errMFAPassword) {
			t.Fatalf("guess %d: %v", n, err)
		}
	}
	if waited == 0 {
		t.Fatal("guesses past the free ones were not slowed down")
	}
	if err := f.reauthFrom("198.51.200.7", FreshAuthProof{Password: "not-the-password"}); !errors.Is(err, errMFALocked) {
		t.Fatalf("a guess past the account cap from a fresh address: %v", err)
	}
	if err := f.reauthFrom("198.51.201.7", FreshAuthProof{Password: f.password}); !errors.Is(err, errMFALocked) {
		t.Fatalf("the right password past the cap: %v", err)
	}
}

func TestReauthenticate_TheRightPasswordClearsTheAccountCount(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	const accountCap = 30
	f.h.auth.SetAccountFailureCap(accountCap)
	f.h.auth.SetLoginSleep(func(context.Context, time.Duration) error { return nil })
	for round := 0; round < 2; round++ {
		for n := 0; n < accountCap-1; n++ {
			_ = f.reauthFrom(fmt.Sprintf("198.51.%d.%d", round, n), FreshAuthProof{Password: "not-the-password"})
		}
		if err := f.reauthFrom("203.0.113.50", FreshAuthProof{Password: f.password}); err != nil {
			t.Fatalf("round %d: the right password under the cap: %v", round, err)
		}
	}
}

// A check the password gate was too busy to run guessed nothing, so it is
// given back on the address and on the account.
func TestReauthenticate_ABusyGateSpendsNoGuess(t *testing.T) {
	f := newMFAFixture(t)
	f.h.auth.SetAccountFailureCap(accountFreeFailures + 2)
	f.h.auth.SetLoginSleep(func(context.Context, time.Duration) error { return nil })
	original := verifyPassword
	busy := true
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		if busy {
			return false, auth.ErrBusy
		}
		return original(ctx, password, hash, client)
	}
	t.Cleanup(func() { verifyPassword = original })
	for n := 0; n < accountFreeFailures+defaultLoginAttempts+3; n++ {
		if err := f.reauth(FreshAuthProof{Password: f.password}); !errors.Is(err, auth.ErrBusy) {
			t.Fatalf("busy answer %d: %v", n, err)
		}
	}
	busy = false
	if err := f.reauth(FreshAuthProof{Password: f.password}); err != nil {
		t.Fatalf("busy answers were counted as guesses: %v", err)
	}
}

// A request that leaves the password or the code out is refused without being
// counted as a guess, so a client bug cannot lock the account.
func TestReauthenticate_AMissingPasswordOrCodeSpendsNoGuess(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	for n := 0; n < defaultLoginAttempts+studioMFAMaxFailures+2; n++ {
		if err := f.reauth(FreshAuthProof{Code: "000000"}); !errors.Is(err, errMFAPassword) {
			t.Fatalf("no password: %v", err)
		}
	}
	for n := 0; n < studioMFAMaxFailures+2; n++ {
		if err := f.reauth(FreshAuthProof{Password: f.password}); !errors.Is(err, errMFACode) {
			t.Fatalf("no code: %v", err)
		}
	}
	if err := f.reauth(FreshAuthProof{Password: f.password, Code: f.code(t, secret)}); err != nil {
		t.Fatalf("the account was locked by requests that guessed nothing: %v", err)
	}
}

// Studio signs the person out on any 401, so a wrong code answers 400 here.
func TestRefuseReauth_StatusCodes(t *testing.T) {
	f := newMFAFixture(t)
	for name, tc := range map[string]struct {
		err  error
		code int
	}{
		"wrong password": {errMFAPassword, http.StatusForbidden},
		"wrong code":     {errMFACode, http.StatusBadRequest},
		"not enrolled":   {errMFANotEnrolled, http.StatusBadRequest},
		"locked":         {errMFALocked, http.StatusTooManyRequests},
		"password lock":  {errPasswordLocked, http.StatusTooManyRequests},
		"vault":          {errMFAVault, http.StatusServiceUnavailable},
		"unknown":        {errors.New("pq: 10.0.0.5"), http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		f.h.RefuseReauth(rec, tc.err)
		if rec.Code != tc.code {
			t.Errorf("%s = %d, want %d", name, rec.Code, tc.code)
		}
		if rec.Code == http.StatusUnauthorized {
			t.Errorf("%s answers 401, which signs the person out of Studio", name)
		}
	}
}

func TestRefuseReauth_APasswordLockSaysToWaitTheSignInWindow(t *testing.T) {
	f := newMFAFixture(t)
	rec := httptest.NewRecorder()
	f.h.RefuseReauth(rec, errPasswordLocked)
	if got, want := rec.Header().Get("Retry-After"), strconv.Itoa(int(defaultLoginWindow.Seconds())); got != want {
		t.Fatalf("Retry-After = %q, want %q", got, want)
	}
	if !strings.Contains(rec.Body.String(), "sign-in attempts") {
		t.Fatalf("a password lock answered as a second-step lock: %s", rec.Body)
	}
	if !errors.Is(errPasswordLocked, errMFALocked) {
		t.Fatal("a password lock must still read as locked")
	}
}
