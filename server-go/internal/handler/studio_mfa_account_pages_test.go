package handler

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/go-chi/chi/v5"
)

// newAccountPagesFixture is the account fixture with sign-in, the two-step pages and the session list
// on one router, so a test can go from a sign-in to the account pages. Its counts run on the fixture's
// clock.
func newAccountPagesFixture(t *testing.T) *accountFixture {
	t.Helper()
	f := newAccountFixture(t)
	f.h.auth.SetRateCounter(ratelimit.NewMemoryWithClock(func() time.Time { return f.clock }))
	sessions := NewStudioSessionsHandler(f.ts, f.audit)
	signedIn := []func(http.Handler) http.Handler{auth.RequireAuth, auth.RequireSessionCredential}
	r := chi.NewRouter()
	r.Use(auth.ExtractAuth(&storeLookup{us: f.us, ts: f.ts}))
	r.Route("/api/auth", func(r chi.Router) {
		r.Post("/login", f.h.auth.Login)
		r.Post("/login/mfa", f.h.CompleteLogin)
		r.With(signedIn...).Route("/mfa", func(r chi.Router) {
			r.Post("/enroll", f.h.Enroll)
			r.Post("/enroll/confirm", f.h.ConfirmEnrollment)
			r.Post("/disable", f.h.Disable)
			r.Post("/recovery-codes", f.h.RegenerateRecoveryCodes)
		})
		r.With(signedIn...).Route("/sessions", sessions.Routes)
		f.account.Routes(r, StudioAccountLimits{SignedIn: signedIn})
	})
	f.r = r
	return f
}

// callFrom is call from the given address.
func (f *accountFixture) callFrom(ip, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(ReturnSessionTokenHeader, "true")
	req.RemoteAddr = ip + ":40000"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

func (f *accountFixture) disableWith(token, field, value string) *httptest.ResponseRecorder {
	return f.call(http.MethodPost, mfaDisable, token, `{"`+field+`":"`+value+`"}`)
}

func (f *accountFixture) changePasswordWithRecovery(token, recovery string) *httptest.ResponseRecorder {
	return f.call(http.MethodPost, accountPasswordPath, token,
		`{"currentPassword":"`+f.password+`","newPassword":"`+accountNewPassword+`","recoveryCode":"`+recovery+`"}`)
}

// sessionFromSecondStep signs in with the password and then the given code, and returns the session.
func (f *accountFixture) sessionFromSecondStep(t *testing.T, field, value string) string {
	t.Helper()
	w := f.secondStep(f.passwordStep(t), field, value)
	token, _ := decodeMFABody(t, w)["token"].(string)
	if w.Code != http.StatusOK || token == "" {
		t.Fatalf("second step with a %s: %d %s", field, w.Code, w.Body.String())
	}
	return token
}

// The guard: after wrong app codes at sign-in, the account holder signs in with a recovery code and
// changes the password with another one. App codes at sign-in stay locked.
func TestARecoveryCodeChangesThePasswordWhileTheCodesAreLocked(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, codes := f.enrol(t)
	f.lockAppCodes(t, secret)
	session := f.sessionFromSecondStep(t, "recoveryCode", codes[0])
	before := f.passwordHash()
	if w := f.changePasswordWithRecovery(session, codes[1]); w.Code != http.StatusOK {
		t.Fatalf("a new password with a recovery code while app codes are locked: %d %s, want 200", w.Code, w.Body.String())
	}
	if f.passwordHash() == before {
		t.Fatal("the password did not change")
	}
	f.password = accountNewPassword
	if w := f.secondStep(f.passwordStep(t), "code", f.code(t, secret)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("app codes at sign-in after the change: %d, want them still locked (429)", w.Code)
	}
}

func TestNewRecoveryCodesCanBeMadeWhileTheCodesAreLocked(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, codes := f.enrol(t)
	f.lockAppCodes(t, secret)
	w := f.regenerate(f.password, "code", f.code(t, secret))
	if w.Code != http.StatusOK {
		t.Fatalf("new recovery codes with the app while app codes are locked at sign-in: %d %s, want 200", w.Code, w.Body.String())
	}
	if fresh, _ := decodeMFABody(t, w)["recoveryCodes"].([]any); len(fresh) != studioMFARecoveryN {
		t.Fatalf("new recovery codes: %s", w.Body.String())
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", codes[0]); w.Code != http.StatusUnauthorized {
		t.Fatalf("an old recovery code after new ones were made: %d, want 401", w.Code)
	}
}

func TestTwoStepCanBeTurnedOffWhileTheCodesAreLocked(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, codes := f.enrol(t)
	f.lockAppCodes(t, secret)
	if w := f.disableWith(f.session, "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("turning two-step off with a recovery code while app codes are locked: %d %s, want 200", w.Code, w.Body.String())
	}
}

// The other way round: wrong codes on the account pages do not lock sign-in.
func TestWrongCodesOnAccountPagesDoNotLockSignIn(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, _ := f.enrol(t)
	for i := 0; i < studioMFAMaxFailures; i++ {
		if w := f.disableWith(f.session, "code", "000000"); w.Code != http.StatusBadRequest {
			t.Fatalf("wrong code %d on the account page: %d", i, w.Code)
		}
	}
	if w := f.secondStep(f.passwordStep(t), "code", f.code(t, secret)); w.Code != http.StatusOK {
		t.Fatalf("the right app code at sign-in after wrong codes on the account page: %d %s, want 200", w.Code, w.Body.String())
	}
}

// The account pages share one count per account, whichever page and address the wrong codes come from;
// it ends with its window, and a right code clears it.
func TestWrongCodesOnAccountPagesAreLimitedPerAccount(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, _ := f.enrol(t)
	for i := 0; i < 3; i++ {
		if err := f.reauthFrom("203.0.113.9", FreshAuthProof{Password: f.password, Code: "000000"}); err == nil {
			t.Fatal("a wrong code was taken")
		}
	}
	for i := 0; i < 2; i++ {
		if w := f.callFrom("198.51.100.7", http.MethodPost, mfaDisable, f.session, `{"code":"000000"}`); w.Code != http.StatusBadRequest {
			t.Fatalf("wrong code on turn-off: %d", w.Code)
		}
	}
	w := f.regenerate(f.password, "code", f.code(t, secret))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("a right code after the account pages' wrong codes: %d %v, want 429 with Retry-After", w.Code, w.Header())
	}
	f.clock = f.clock.Add(studioMFALockFor)
	if w := f.regenerate(f.password, "code", f.code(t, secret)); w.Code != http.StatusOK {
		t.Fatalf("a right code once the window ended: %d %s, want 200", w.Code, w.Body.String())
	}
	f.clock = f.clock.Add(time.Minute)
	for i := 0; i < studioMFAMaxFailures-1; i++ {
		f.disableWith(f.session, "code", "000000")
	}
	if err := f.reauth(FreshAuthProof{Password: f.password, Code: f.code(t, secret)}); err != nil {
		t.Fatalf("a right code within the count: %v", err)
	}
	for i := 0; i < studioMFAMaxFailures-1; i++ {
		f.disableWith(f.session, "code", "000000")
	}
	f.clock = f.clock.Add(time.Minute)
	if err := f.reauth(FreshAuthProof{Password: f.password, Code: f.code(t, secret)}); err != nil {
		t.Fatalf("a right code must clear the count: %v", err)
	}
}

// accountPagesDown cannot read the account pages' count; the sign-in counts still work.
type accountPagesDown struct{ ratelimit.Counter }

func (c accountPagesDown) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	if strings.Contains(key, "studio-mfa-session") {
		return ratelimit.Result{}, errCounterUnreadable
	}
	return c.Counter.Take(ctx, key, limit, window)
}

func TestAccountPageCodesFailClosedWhenTheCountIsDown(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, _ := f.enrol(t)
	f.h.auth.SetRateCounter(accountPagesDown{ratelimit.NewMemory()})
	before := f.passwordHash()
	w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, f.code(t, secret), false))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("a right code while the count cannot be read: %d %s, want 503 with Retry-After", w.Code, w.Body.String())
	}
	if f.passwordHash() != before {
		t.Fatal("the password changed while its code could not be counted")
	}
	if w := f.disableWith(f.session, "code", f.code(t, secret)); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("turn-off while the count cannot be read: %d, want 503", w.Code)
	}
}

func TestParallelAccountPageGuessesStayWithinTheCount(t *testing.T) {
	const guesses = 10
	f := newAccountPagesFixture(t)
	f.enrol(t)
	answers := make(chan int, guesses)
	var wg sync.WaitGroup
	for i := 0; i < guesses; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers <- f.disableWith(f.session, "code", "000000").Code
		}()
	}
	wg.Wait()
	close(answers)
	got := map[int]int{}
	for code := range answers {
		got[code]++
	}
	if got[http.StatusBadRequest] > studioMFAMaxFailures || got[http.StatusBadRequest]+got[http.StatusTooManyRequests] != guesses {
		t.Fatalf("parallel wrong codes: %v, want at most %d checked and the rest 429", got, studioMFAMaxFailures)
	}
}

// Wrong codes sent from another session hold the account pages until their window ends; signing the
// other sessions out ends that session, and after the window the account holder changes the password.
func TestWrongCodesFromAnotherSessionHoldTheAccountPagesForOneWindow(t *testing.T) {
	cheapPasswords(t)
	f := newAccountPagesFixture(t)
	secret, _ := f.enrol(t)
	f.clock = f.clock.Add(time.Minute)
	other := f.sessionFromSecondStep(t, "code", f.code(t, secret))
	for i := 0; i < studioMFAMaxFailures; i++ {
		f.disableWith(other, "code", "000000")
	}
	f.clock = f.clock.Add(time.Minute)
	if w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, f.code(t, secret), false)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a right code while the pages are held: %d, want 429", w.Code)
	}
	if w := f.call(http.MethodPost, "/api/auth/sessions/revoke-others", f.session, ""); w.Code != http.StatusOK {
		t.Fatalf("sign out the other sessions: %d %s", w.Code, w.Body.String())
	}
	if f.alive(other) {
		t.Fatal("the other session is still alive")
	}
	f.clock = f.clock.Add(studioMFALockFor)
	if w := f.call(http.MethodPost, accountPasswordPath, f.session, f.passwordBody(f.password, accountNewPassword, f.code(t, secret), false)); w.Code != http.StatusOK {
		t.Fatalf("a right code once the window ended: %d %s, want 200", w.Code, w.Body.String())
	}
}

// The sign-in lock belongs to the sign-in step alone: every other route that takes a code uses the
// account pages' own count. A new caller of the sign-in lock turns this red.
func TestOnlyTheSignInStepUsesTheSignInLock(t *testing.T) {
	cheapPasswords(t)
	onlyCaller := map[string]string{"checkSecondFactor": "checkSignInFactor", "reserveAttempt": "checkSecondFactor"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		for _, wrong := range callsOutside(t, fset, name, onlyCaller) {
			t.Error(wrong)
		}
	}
}

// callsOutside lists the calls in file name to a watched function from any function but its one caller.
func callsOutside(t *testing.T, fset *token.FileSet, name string, onlyCaller map[string]string) []string {
	t.Helper()
	src, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var wrong []string
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			callee := calledName(node)
			if caller, watched := onlyCaller[callee]; watched && fn.Name.Name != caller {
				wrong = append(wrong, fmt.Sprintf("%s: %s calls %s; only %s may", fset.Position(node.Pos()), fn.Name.Name, callee, caller))
			}
			return true
		})
	}
	return wrong
}

// calledName is the method name of a call like x.name(...), else "".
func calledName(node ast.Node) string {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return ""
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		return sel.Sel.Name
	}
	return ""
}
