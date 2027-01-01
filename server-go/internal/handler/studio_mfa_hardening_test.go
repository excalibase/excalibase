package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/totp"
)

// barrierVault holds every Get until n callers have arrived, so all concurrent
// guesses are in flight together before any of them is counted.
type barrierVault struct {
	studioMFAVault
	wg *sync.WaitGroup
}

func (b barrierVault) Get(p string) (map[string]string, error) {
	b.wg.Done()
	b.wg.Wait()
	return b.studioMFAVault.Get(p)
}

const parallelGuesses = 40

func TestStudioMFAParallelGuessesAreCountedBeforeTheyAreChecked(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	// More password steps than one account may take in a minute: not what this test is about.
	f.h.auth.rightByAccount = ratelimit.NewLimiter(ratelimit.NewMemory(), "test-setup", parallelGuesses, time.Minute)
	tokens := make([]string, parallelGuesses)
	for i := range tokens {
		tokens[i] = f.passwordStep(t)
	}
	var wg sync.WaitGroup
	wg.Add(parallelGuesses)
	f.h.vault = barrierVault{studioMFAVault: f.vault, wg: &wg}
	var wrong atomic.Int32
	var done sync.WaitGroup
	for _, token := range tokens {
		done.Add(1)
		go func() {
			defer done.Done()
			if strings.Contains(f.secondStep(token, "code", "000000").Body.String(), msgMFAInvalidCode) {
				wrong.Add(1)
			}
		}()
	}
	done.Wait()
	if wrong.Load() > studioMFAMaxFailures {
		t.Fatalf("account lock raced: %d guesses were checked against the secret, limit %d", wrong.Load(), studioMFAMaxFailures)
	}
}

func TestStudioMFAParallelGuessesOnOneTokenAreCountedToo(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	f.store.factors[mfaUserID].LockedUntil = nil
	token := f.passwordStep(t)
	var wg sync.WaitGroup
	wg.Add(parallelGuesses)
	f.h.vault = barrierVault{studioMFAVault: f.vault, wg: &wg}
	var wrong atomic.Int32
	var done sync.WaitGroup
	for i := 0; i < parallelGuesses; i++ {
		done.Add(1)
		go func() {
			defer done.Done()
			if strings.Contains(f.secondStep(token, "code", "000000").Body.String(), msgMFAInvalidCode) {
				wrong.Add(1)
			}
		}()
	}
	done.Wait()
	if wrong.Load() > studioMFAMaxAttempts {
		t.Fatalf("token count raced: %d guesses were checked, limit %d", wrong.Load(), studioMFAMaxAttempts)
	}
}

func TestStudioMFAEnrolNeedsTheCurrentPassword(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	for _, body := range []string{`{}`, `{"password":"not-the-password"}`} {
		w := f.call(http.MethodPost, mfaEnrollPath, f.session, body)
		if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("body %q: %d %s", body, w.Code, w.Body.String())
		}
	}
	if len(f.vault.data) != 0 || f.store.factors[mfaUserID] != nil {
		t.Fatal("a refused password must start nothing")
	}
}

func TestStudioMFAConfirmNeedsTheCurrentPasswordToo(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	code, _ := totp.Code(decodeMFABody(t, w)["secret"].(string), f.clock)
	w = f.call(http.MethodPost, mfaConfirm, f.session, `{"password":"wrong-password-xyz","code":"`+code+`"}`)
	if w.Code != http.StatusForbidden || f.store.factors[mfaUserID].Enrolled() {
		t.Fatalf("a stolen session without the password must not finish enrolment: %d", w.Code)
	}
}

func TestStudioMFAPasswordGuessesOnEnrolAreLimited(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	var last int
	for i := 0; i < defaultLoginAttempts+2; i++ {
		last = f.call(http.MethodPost, mfaEnrollPath, f.session, `{"password":"guess"}`).Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("the password cannot be guessed through enrolment: %d", last)
	}
	if w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword("")); w.Code != http.StatusTooManyRequests {
		t.Fatalf("even the right password waits while limited: %d", w.Code)
	}
}

func (f *mfaFixture) addToken(hash, user, scopes string) {
	now := time.Now()
	f.ts.tokens[hash] = &domain.AccessToken{TokenHash: hash, UserID: user, Scopes: scopes, CreatedAt: &now}
}

func TestStudioMFAEnrolmentRevokesAccessTokensAndOtherSessionsButKeepsThisOne(t *testing.T) {
	f := newMFAFixture(t)
	f.addToken("pat-old", mfaUserID, "write")
	f.addToken("session-other", mfaUserID, "session")
	f.addToken("pat-of-someone-else", mfaAdminID, "write")
	f.enrol(t)
	for _, gone := range []string{"pat-old", "session-other"} {
		if f.ts.tokens[gone] != nil {
			t.Fatalf("%s must be revoked once the second step is on", gone)
		}
	}
	if f.ts.tokens[auth.HashToken(f.session)] == nil {
		t.Fatal("the session that enrolled must stay")
	}
	if f.ts.tokens["pat-of-someone-else"] == nil {
		t.Fatal("another account's tokens are not touched")
	}
}

func TestStudioMFAEnrolmentAlsoEndsATokenMadeWhileItWasBeingConfirmed(t *testing.T) {
	f := newMFAFixture(t)
	f.store.onConfirm = func() { f.addToken("pat-late", mfaUserID, "write") }
	f.enrol(t)
	if f.ts.tokens["pat-late"] != nil {
		t.Fatal("a token minted between the first sweep and the switch must die too")
	}
	if f.ts.tokens[auth.HashToken(f.session)] == nil {
		t.Fatal("the session that enrolled must stay")
	}
}

func TestStudioMFAEnrolPasswordGuessesShareTheBudgetOfSignIn(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	for i := 0; i < defaultLoginAttempts-1; i++ {
		req := httptest.NewRequest(http.MethodPost, routeLogin, strings.NewReader(`{"username":"mfauser","password":"wrong-guess"}`))
		f.r.ServeHTTP(httptest.NewRecorder(), req)
	}
	if w := f.call(http.MethodPost, mfaEnrollPath, f.session, `{"password":"guess"}`); w.Code != http.StatusForbidden {
		t.Fatalf("the last guess of the shared budget is still checked: %d", w.Code)
	}
	if w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword("")); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a stolen session gets no extra guesses beyond sign-in's: %d", w.Code)
	}
}

func TestStudioMFAEnrolmentRevokesNothingWhenTheCodeIsWrong(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	f.addToken("pat-old", mfaUserID, "write")
	f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	f.call(http.MethodPost, mfaConfirm, f.session, f.withPassword("000000"))
	if f.ts.tokens["pat-old"] == nil {
		t.Fatal("nothing is revoked until the second step is really on")
	}
}

func TestStudioMFAEnrolmentFailsClosedWhenTokensCannotBeRevoked(t *testing.T) {
	f := newMFAFixture(t)
	f.addToken("pat-old", mfaUserID, "write")
	w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	code, _ := totp.Code(decodeMFABody(t, w)["secret"].(string), f.clock)
	f.ts.failDelete = true
	if w := f.call(http.MethodPost, mfaConfirm, f.session, f.withPassword(code)); w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d", w.Code)
	}
	if f.store.factors[mfaUserID].Enrolled() {
		t.Fatal("the second step must not turn on while old credentials stay alive")
	}
}

func TestStudioMFAAdminResetRevokesTheTargetsSessionsAndTokens(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	f.addToken("pat-old", mfaUserID, "write")
	admin := f.signIn(t, "boss")
	if w := f.call(http.MethodPost, "/api/auth/users/"+mfaUserID+"/mfa/reset", admin, ""); w.Code != http.StatusOK {
		t.Fatalf("reset: %d", w.Code)
	}
	for hash, tok := range f.ts.tokens {
		if tok.UserID == mfaUserID {
			t.Fatalf("token %s of the reset account is still alive", hash)
		}
	}
	if f.ts.tokens[auth.HashToken(admin)] == nil {
		t.Fatal("the admin's own session stays")
	}
}

func TestStudioMFAAdminResetFailsClosedWhenTokensCannotBeRevoked(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	admin := f.signIn(t, "boss")
	f.ts.failDelete = true
	if w := f.call(http.MethodPost, "/api/auth/users/"+mfaUserID+"/mfa/reset", admin, ""); w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d", w.Code)
	}
	if !f.store.factors[mfaUserID].Enrolled() {
		t.Fatal("the reset must not half-apply")
	}
}

func TestStudioMFAAdminResetRefusesAnAccessToken(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	pat := testutil.FixtureToken("admin-pat")
	f.addToken(auth.HashToken(pat), mfaAdminID, "write")
	if w := f.call(http.MethodPost, "/api/auth/users/"+mfaUserID+"/mfa/reset", pat, ""); w.Code != http.StatusForbidden {
		t.Fatalf("an access token must not reset another account's second step: %d", w.Code)
	}
}

// The password guesses enrolment takes count in the shared counter, like sign-in's.
func TestStudioMFAEnrolFailsClosedWhenTheAttemptCounterIsDown(t *testing.T) {
	f := newMFAFixture(t)
	f.h.auth.SetRateCounter(unreadableCounter{})
	w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("the right password must still wait while guesses cannot be counted: %d", w.Code)
	}
	if len(f.vault.data) != 0 {
		t.Fatal("a refused password must start nothing")
	}
}
