package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/loginguard"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

// identifierLoginRouter holds one verified account that joined through a
// provider: its username is generated and its address is mixed case.
func identifierLoginRouter(t *testing.T, limit int) (chi.Router, *domain.User, string) {
	t.Helper()
	us := newMockUserStore()
	password := testutil.FixturePassword("erin-login")
	hash := testutil.FixtureVerifiableHash(password)
	now := time.Now()
	user := &domain.User{
		ID: "u-erin", Username: "erin-3fa9c1", Email: "Erin@Example.test", PasswordHash: hash,
		Active: true, Kind: domain.UserKindHuman, EmailVerifiedAt: &now, CreatedAt: &now,
	}
	us.users[user.ID] = user
	h := NewAuthHandler(us, newMockTokenStore())
	h.SetLoginGuard(loginguard.New(ratelimit.NewMemory(), limit, time.Hour))
	r := chi.NewRouter()
	r.Post(routeLogin, h.Login)
	return r, user, password
}

func TestLoginAcceptsTheAccountsEmailInAnyCase(t *testing.T) {
	r, _, password := identifierLoginRouter(t, 10)
	if w := doRequest(r, "POST", routeLogin, loginBody("erin@example.TEST", password)); w.Code != http.StatusOK {
		t.Fatalf("sign-in by e-mail: got %d %s", w.Code, w.Body.String())
	}
}

func TestLoginStillAcceptsTheUsername(t *testing.T) {
	r, user, password := identifierLoginRouter(t, 10)
	if w := doRequest(r, "POST", routeLogin, loginBody(user.Username, password)); w.Code != http.StatusOK {
		t.Fatalf("sign-in by username: got %d %s", w.Code, w.Body.String())
	}
}

// A username matches ignoring case, as an address does: no two accounts differ only by case.
func TestLoginFoldsTheUsername(t *testing.T) {
	r, _, password := identifierLoginRouter(t, 10)
	if w := doRequest(r, "POST", routeLogin, loginBody("ERIN-3FA9C1", password)); w.Code != http.StatusOK {
		t.Fatalf("username in another case: got %d, want 200", w.Code)
	}
}

func TestLoginAnswersAnUnknownAddressLikeAWrongPassword(t *testing.T) {
	r, user, _ := identifierLoginRouter(t, 10)
	unknown := doRequest(r, "POST", routeLogin, loginBody("nobody@example.test", "wrong-pass"))
	wrong := doRequest(r, "POST", routeLogin, loginBody(user.Email, "wrong-pass"))
	if unknown.Code != http.StatusUnauthorized || wrong.Code != http.StatusUnauthorized {
		t.Fatalf("codes unknown=%d wrong=%d, want 401 for both", unknown.Code, wrong.Code)
	}
	if unknown.Body.String() != wrong.Body.String() {
		t.Fatalf("bodies differ:\nunknown: %s\nwrong:   %s", unknown.Body.String(), wrong.Body.String())
	}
}

// Every refusal pays for one password hash, so the answer time does not tell
// a registered identifier from an unknown one.
func TestLoginHashesThePasswordEvenForAnUnknownIdentifier(t *testing.T) {
	r, _, _ := identifierLoginRouter(t, 10)
	calls := 0
	original := verifyPassword
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		calls++
		return original(ctx, password, hash, client)
	}
	t.Cleanup(func() { verifyPassword = original })

	for _, identifier := range []string{"nobody@example.test", "nobody"} {
		calls = 0
		doRequest(r, "POST", routeLogin, loginBody(identifier, "wrong-pass"))
		if calls != 1 {
			t.Errorf("%q: password checked %d times, want 1", identifier, calls)
		}
	}
}

func TestLoginRefusesAServicePrincipalByItsAddress(t *testing.T) {
	r, user, password := identifierLoginRouter(t, 10)
	user.Kind = domain.UserKindService
	if w := doRequest(r, "POST", routeLogin, loginBody(user.Email, password)); w.Code != http.StatusUnauthorized {
		t.Fatalf("service principal by address: got %d, want 401", w.Code)
	}
}

// Switching between the username and the address does not buy more guesses.
func TestLoginGuessBudgetIsSharedByUsernameAndEmail(t *testing.T) {
	r, user, password := identifierLoginRouter(t, 2)
	doRequest(r, "POST", routeLogin, loginBody(user.Username, "wrong"))
	doRequest(r, "POST", routeLogin, loginBody(user.Email, "wrong"))
	if w := doRequest(r, "POST", routeLogin, loginBody("ERIN@example.test", password)); w.Code != http.StatusTooManyRequests {
		t.Fatalf("third attempt by another identifier: got %d, want 429", w.Code)
	}
}

func recordedLoginFrom(r chi.Router, ip, username, password string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", routeLogin, strings.NewReader(loginBody(username, password)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":40000"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// turnsBefore holds the gate's place for a while in every password check of flood,
// and reports for each check of another address how many of flood's checks began
// while it waited for its turn.
func turnsBefore(t *testing.T, flood string, hold time.Duration) *atomic.Int32 {
	t.Helper()
	original := verifyPassword
	var began, waitedFor atomic.Int32
	verifyPassword = func(ctx context.Context, password, hash, from string) (bool, error) {
		before := began.Load()
		if err := auth.RunInPasswordGate(from, func() {
			if from == flood {
				began.Add(1)
				time.Sleep(hold)
				return
			}
			waitedFor.Store(began.Load() - before)
		}); err != nil {
			return false, err
		}
		return original(ctx, password, hash, from)
	}
	t.Cleanup(func() { verifyPassword = original })
	return &waitedFor
}

// floodFrom keeps one client address busy with sign-ins for unknown names until
// the returned stop is called.
func floodFrom(r chi.Router, ip string, workers int) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for attempt := 0; ; attempt++ {
				select {
				case <-done:
					return
				default:
				}
				recordedLoginFrom(r, ip, fmt.Sprintf("ghost-%d-%d", worker, attempt), "wrong-pass")
			}
		}()
	}
	return func() { close(done); wg.Wait() }
}

// One flooding address cannot fill the gate: a real admin signing in from
// another address still gets in (EXC-749). It counts turns, not time, so a slow
// machine changes nothing.
func TestLoginFromAnotherAddressSucceedsDuringAFlood(t *testing.T) {
	const places, workers, attempts = 4, 32, 20
	r, user, password := guardedLoginRouter(t, 1_000_000)
	defer auth.ConfigurePasswordGate(places, time.Minute)()
	recordedLoginFrom(r, "203.0.113.1", "warm-up", "wrong-pass")
	waitedFor := turnsBefore(t, "203.0.113.1", 20*time.Millisecond)
	defer floodFrom(r, "203.0.113.1", workers)()

	for attempt := range attempts {
		waitUntilWaiting(t, workers/2)
		if w := recordedLoginFrom(r, "198.51.100.7", user, password); w.Code != http.StatusOK {
			t.Fatalf("sign-in %d from a quiet address during the flood: got %d %s, want 200", attempt, w.Code, w.Body.String())
		}
		// Those already in a place, and one turn of the flood's before its own.
		if got := waitedFor.Load(); got > places+2 {
			t.Fatalf("sign-in %d waited for %d checks of the flooding address, which has at least %d in line", attempt, got, workers/2)
		}
	}
}

// waitUntilWaiting returns once at least n callers wait for a turn.
func waitUntilWaiting(t *testing.T, n int) {
	t.Helper()
	for end := time.Now().Add(time.Minute); auth.PasswordGateWaiting() < n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("only %d wait in line, want %d", auth.PasswordGateWaiting(), n)
		}
	}
}

// holdGateFull takes the only slot of the password gate for holder and
// keeps it until the returned release is called, so every sign-in meets a busy
// gate without any load or timing race.
func holdGateFull(t *testing.T, holder string) (release func()) {
	t.Helper()
	taken, free := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- auth.RunInPasswordGate(holder, func() { close(taken); <-free })
	}()
	select {
	case <-taken:
	case <-time.After(5 * time.Second):
		t.Fatal("the gate slot was never taken")
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(free)
			if err := <-finished; err != nil {
				t.Errorf("holding the gate slot: %v", err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

// The refusal must not say whether an account exists: while the gate is full,
// wrong passwords for a real account and for unknown names are refused with the
// very same answer, every time, and once it frees both get the same 401.
func TestBusyRefusalDoesNotTellARealAccountFromAnUnknownName(t *testing.T) {
	const prober = "203.0.113.1"
	// The slot is held by another address (the global gate is full) and by the
	// prober itself (its own share is full).
	for name, holder := range map[string]string{"gate full": "192.0.2.99", "own share full": prober} {
		t.Run(name, func(t *testing.T) {
			r, user, _ := guardedLoginRouter(t, 1_000_000)
			defer auth.ConfigurePasswordGate(1, 20*time.Millisecond)()
			recordedLoginFrom(r, prober, "warm-up", "wrong-pass")
			release := holdGateFull(t, holder)

			const probes = 10
			for attempt := 0; attempt < probes; attempt++ {
				known := recordedLoginFrom(r, prober, user, "wrong-pass")
				unknown := recordedLoginFrom(r, prober, fmt.Sprintf("nobody-%d", attempt), "wrong-pass")
				assertSameBusyRefusal(t, attempt, known, unknown)
			}

			release()
			known := recordedLoginFrom(r, prober, user, "wrong-pass")
			unknown := recordedLoginFrom(r, prober, "nobody-after", "wrong-pass")
			if known.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized || known.Body.String() != unknown.Body.String() {
				t.Fatalf("after the gate freed: known %d %q, unknown %d %q, want the same 401", known.Code, known.Body.String(), unknown.Code, unknown.Body.String())
			}
		})
	}
}

func assertSameBusyRefusal(t *testing.T, attempt int, known, unknown *httptest.ResponseRecorder) {
	t.Helper()
	for name, w := range map[string]*httptest.ResponseRecorder{"known": known, "unknown": unknown} {
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("probe %d, %s: got %d %s, want a 503 busy refusal", attempt, name, w.Code, w.Body.String())
		}
		if w.Header().Get(headerRetryAfter) == "" {
			t.Fatalf("probe %d, %s: a busy refusal without Retry-After", attempt, name)
		}
	}
	if known.Body.String() != unknown.Body.String() || known.Header().Get(headerRetryAfter) != unknown.Header().Get(headerRetryAfter) {
		t.Fatalf("probe %d: refusals differ by account:\nknown:   %s (Retry-After %q)\nunknown: %s (Retry-After %q)", attempt, known.Body.String(), known.Header().Get(headerRetryAfter), unknown.Body.String(), unknown.Header().Get(headerRetryAfter))
	}
}
