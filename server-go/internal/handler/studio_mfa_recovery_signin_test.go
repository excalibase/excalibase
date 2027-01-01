package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/totp"
)

// lockAppCodes sends studioMFAMaxFailures wrong app codes, each on its own interim token, and checks
// that the right app code is then refused.
func (f *mfaFixture) lockAppCodes(t *testing.T, secret string) {
	t.Helper()
	for i := 0; i < studioMFAMaxFailures; i++ {
		if w := f.secondStep(f.passwordStep(t), "code", "000000"); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong app code %d: %d", i, w.Code)
		}
	}
	good, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(f.passwordStep(t), "code", good); w.Code != http.StatusTooManyRequests {
		t.Fatalf("the right app code while locked: %d, want 429", w.Code)
	}
}

func (f *mfaFixture) secondStepFrom(ip, token, field, value string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, mfaStepPath, strings.NewReader(`{"mfaToken":"`+token+`","`+field+`":"`+value+`"}`))
	req.Header.Set(ReturnSessionTokenHeader, "true")
	req.RemoteAddr = ip + ":40000"
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

// Wrong app codes lock the app codes, not the account holder: a recovery code still signs in, and the
// app codes stay locked after it.
func TestARecoveryCodeGetsInWhileTheCodesAreLocked(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, codes := f.enrol(t)
	f.lockAppCodes(t, secret)
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("a recovery code while the app codes are locked: %d %s, want 200", w.Code, w.Body.String())
	}
	good, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(f.passwordStep(t), "code", good); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a recovery sign-in must not lift the lock on app codes: %d, want 429", w.Code)
	}
}

func TestWrongRecoveryCodesDoNotLockTheAppCodes(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	for i := 0; i < studioMFAMaxFailures; i++ {
		if w := f.secondStep(f.passwordStep(t), "recoveryCode", "wrong-recovery-"+string(rune('a'+i))); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong recovery code %d: %d", i, w.Code)
		}
	}
	good, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(f.passwordStep(t), "code", good); w.Code != http.StatusOK {
		t.Fatalf("the right app code after wrong recovery codes: %d %s, want 200", w.Code, w.Body.String())
	}
}

// Wrong recovery codes stay limited: they burn the interim token they were sent with.
func TestWrongRecoveryCodesBurnOnlyTheirInterimToken(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	_, codes := f.enrol(t)
	token := f.passwordStep(t)
	for i := 0; i < studioMFAMaxAttempts; i++ {
		if w := f.secondStep(token, "recoveryCode", "wrong-recovery-"+string(rune('a'+i))); w.Code != http.StatusUnauthorized {
			t.Fatalf("wrong recovery code %d: %d", i, w.Code)
		}
	}
	if w := f.secondStep(token, "recoveryCode", codes[0]); w.Code != http.StatusUnauthorized {
		t.Fatalf("a burnt token must refuse even a right recovery code: %d", w.Code)
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("the right recovery code on a fresh token: %d %s, want 200", w.Code, w.Body.String())
	}
}

func TestOneRecoveryCodeSignsInOnceWhenSentTwiceAtOnce(t *testing.T) {
	f := newMFAFixture(t)
	secret, codes := f.enrol(t)
	f.lockAppCodes(t, secret)
	tokens := []string{f.passwordStep(t), f.passwordStep(t)}
	answers := make(chan int, len(tokens))
	var wg sync.WaitGroup
	for _, token := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers <- f.secondStep(token, "recoveryCode", codes[0]).Code
		}()
	}
	wg.Wait()
	close(answers)
	got := map[int]int{}
	for code := range answers {
		got[code]++
	}
	if got[http.StatusOK] != 1 || got[http.StatusUnauthorized] != 1 {
		t.Fatalf("one recovery code sent twice at once: %v, want one 200 and one 401", got)
	}
}

// A lock set by wrong app codes while a recovery code is being hashed is kept: the right recovery code
// signs in but does not clear it.
func TestALockSetDuringARecoveryCheckIsKept(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, codes := f.enrol(t)
	token := f.passwordStep(t)
	original := hashRecovery
	t.Cleanup(func() { hashRecovery = original })
	hashRecovery = func(userID, code string) string {
		f.store.mu.Lock()
		until := f.clock.Add(studioMFALockFor)
		f.store.factors[userID].Failures, f.store.factors[userID].LockedUntil = studioMFAMaxFailures, &until
		f.store.mu.Unlock()
		return original(userID, code)
	}
	if w := f.secondStep(token, "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("recovery code: %d %s, want 200", w.Code, w.Body.String())
	}
	hashRecovery = original
	good, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(f.passwordStep(t), "code", good); w.Code != http.StatusTooManyRequests {
		t.Fatalf("the lock set during the recovery check was cleared: %d, want 429", w.Code)
	}
}

// The recovery-code hash at sign-in waits its turn in the password line like a password check: with no
// place it is refused with 503, the code stays unspent, and the same token takes it afterwards.
func TestRecoveryCodeChecksWaitTheirTurnInThePasswordLine(t *testing.T) {
	f := newMFAFixture(t)
	_, codes := f.enrol(t)
	token := f.passwordStep(t)
	restore := auth.ConfigurePasswordGate(0, time.Millisecond)
	w := f.secondStep(token, "recoveryCode", codes[0])
	restore()
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("a full password line: %d %v %s, want 503 with Retry-After", w.Code, w.Header(), w.Body.String())
	}
	if w := f.secondStep(token, "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("the same recovery code once the line is free: %d %s, want 200", w.Code, w.Body.String())
	}
}

// Many recovery-code tries from one address do not hold up an honest sign-in from another: it waits
// for the try that holds the place and at most one more, not for all of them. It counts turns, not
// time, so a slow machine changes nothing.
func TestAnHonestSignInStaysQuickBesideManyRecoveryTries(t *testing.T) {
	const tries = 8
	f := newMFAFixture(t)
	_, codes := f.enrol(t)
	tokens := make([]string, tries)
	for i := range tokens {
		tokens[i] = f.passwordStep(t)
	}
	honest := f.passwordStep(t)
	defer auth.ConfigurePasswordGate(1, time.Minute)()

	free := make(chan struct{})
	var mu sync.Mutex
	var order []string
	original := hashRecovery
	t.Cleanup(func() { hashRecovery = original })
	hashRecovery = func(userID, code string) string {
		mu.Lock()
		order = append(order, code)
		mu.Unlock()
		if code != codes[0] {
			<-free
		}
		return original(userID, code)
	}

	var wg sync.WaitGroup
	defer wg.Wait()
	var once sync.Once
	release := func() { once.Do(func() { close(free) }) }
	defer release() // before wg.Wait: a failed test must not leave the tries hanging
	for i, token := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.secondStepFrom("203.0.113.1", token, "recoveryCode", "wrong-recovery-"+string(rune('a'+i)))
		}()
	}
	waitUntilWaiting(t, tries-1)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.secondStepFrom("198.51.100.7", honest, "recoveryCode", codes[0]) }()
	waitUntilWaiting(t, tries)
	release()

	select {
	case w := <-done:
		if w.Code != http.StatusOK {
			t.Fatalf("the honest sign-in beside the tries: %d %s, want 200", w.Code, w.Body.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the honest sign-in never got its turn")
	}
	mu.Lock()
	defer mu.Unlock()
	for at, code := range order {
		if code == codes[0] && at > 2 {
			t.Fatalf("the honest sign-in waited for %d tries, want at most 2", at)
		}
	}
}
