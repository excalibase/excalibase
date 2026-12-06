package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/totp"
)

func (f *mfaFixture) reauth(proof FreshAuthProof) error {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/ssh-keys/", nil)
	req.RemoteAddr = "203.0.113.9:4000"
	return f.h.Reauthenticate(req, f.us.users[mfaUserID], proof)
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
		hash, err := unusablePasswordHash()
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

// A request that leaves the password or the code out is refused without being
// counted as a guess, so a client bug cannot lock the account.
func TestReauthenticate_AMissingPasswordOrCodeSpendsNoGuess(t *testing.T) {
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
		"locked":         {errMFALocked, http.StatusTooManyRequests},
		"vault":          {errMFAVault, http.StatusServiceUnavailable},
		"unknown":        {errors.New("pq: 10.0.0.5"), http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		f.h.RefuseReauth(rec, tc.err)
		if rec.Code != tc.code {
			t.Errorf("%s = %d, want %d", name, rec.Code, tc.code)
		}
	}
}
