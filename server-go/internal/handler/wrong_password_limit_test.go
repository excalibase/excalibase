package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	"github.com/go-chi/chi/v5"
)

const office = "203.0.113.9"

// officeRouter has `people` accounts that all sit behind one address.
func officeRouter(t *testing.T, people int, counter ratelimit.Counter) (chi.Router, *AuthHandler, string) {
	t.Helper()
	us := newMockUserStore()
	password := testutil.FixturePassword("office-login")
	hash := testutil.FixtureVerifiableHash(password)
	now := time.Now()
	for i := range people {
		id := fmt.Sprintf("u%d", i)
		us.users[id] = &domain.User{ID: id, Username: officeName(i), PasswordHash: hash, Active: true, EmailVerifiedAt: &now, CreatedAt: &now}
	}
	h := NewAuthHandler(us, newMockTokenStore())
	if counter != nil {
		h.SetRateCounter(counter)
	}
	r := chi.NewRouter()
	r.Post(routeLogin, h.Login)
	return r, h, password
}

func officeName(i int) string { return fmt.Sprintf("person%d@example.test", i) }

// wrongFrom sends n wrong sign-ins from ip, each for another name nobody has.
func wrongFrom(t *testing.T, r chi.Router, ip string, n int) {
	t.Helper()
	for i := range n {
		if code := loginFrom(r, ip+":1", fmt.Sprintf("ghost%d", i), "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("wrong sign-in %d answered %d, want 401", i+1, code)
		}
	}
}

func TestOneAddressMaySendAHundredWrongPasswords(t *testing.T) {
	cheapPasswords(t)
	r, _, password := officeRouter(t, 1, nil)
	wrongFrom(t, r, office, wrongPasswordsPerAddress-1)
	if code := loginFrom(r, office+":1", officeName(0), "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("the hundredth answered %d", code)
	}
	for _, name := range []string{officeName(0), "nobody@example.test"} {
		w := recordedLoginFrom(r, office, name, password)
		retry, err := strconv.Atoi(w.Header().Get("Retry-After"))
		if w.Code != http.StatusTooManyRequests || err != nil || retry < 1 || retry > int(wrongPasswordWindow.Seconds()) {
			t.Fatalf("%s after a hundred wrong: %d, Retry-After %q", name, w.Code, w.Header().Get("Retry-After"))
		}
		if !strings.Contains(w.Body.String(), msgTooManySignIns) {
			t.Fatalf("answer %s", w.Body.String())
		}
	}
	if code := loginFrom(r, "198.51.100.7:1", officeName(0), password); code != http.StatusOK {
		t.Fatalf("another address answered %d", code)
	}
}

func TestRightPasswordsAreNeverCountedAgainstTheAddress(t *testing.T) {
	cheapPasswords(t)
	r, _, password := officeRouter(t, 10, nil)
	wrongFrom(t, r, office, wrongPasswordsPerAddress-1)
	for i := range 3 * wrongPasswordsPerAddress {
		if code := loginFrom(r, office+":1", officeName(i%10), password); code != http.StatusOK {
			t.Fatalf("right sign-in %d answered %d", i+1, code)
		}
	}
}

func TestWrongPasswordsCountAnIPv6NetworkAsOneAddress(t *testing.T) {
	cheapPasswords(t)
	r, _, password := officeRouter(t, 1, nil)
	for i := range wrongPasswordsPerAddress {
		loginFrom(r, fmt.Sprintf("[2001:db8:1:2::%x]:1", i+1), fmt.Sprintf("ghost%d", i), "wrong")
	}
	if code := loginFrom(r, "[2001:db8:1:2::ffff]:1", officeName(0), password); code != http.StatusTooManyRequests {
		t.Fatalf("same /64 answered %d", code)
	}
}

func TestARefusalForLoadIsNotAWrongPassword(t *testing.T) {
	r, _, password := officeRouter(t, 1, nil)
	restore := auth.ConfigurePasswordGate(0, time.Millisecond)
	for i := range wrongPasswordsPerAddress + 5 {
		if code := loginFrom(r, office+":1", fmt.Sprintf("ghost%d", i), "wrong"); code != http.StatusServiceUnavailable {
			t.Fatalf("answered %d", code)
		}
	}
	restore()
	if code := loginFrom(r, office+":1", officeName(0), password); code != http.StatusOK {
		t.Fatalf("after the load: %d", code)
	}
}

// countFails reads but cannot write.
type countFails struct{ ratelimit.Counter }

func (c countFails) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	if strings.HasPrefix(key, "signin-wrong|") {
		return ratelimit.Result{}, errors.New("write refused")
	}
	return c.Counter.Take(ctx, key, limit, window)
}

type peekFails struct{ ratelimit.Counter }

func (peekFails) Peek(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errors.New("store away")
}

func TestTheAddressLimitAndAStoreThatIsAway(t *testing.T) {
	r, _, password := officeRouter(t, 1, peekFails{ratelimit.NewMemory()})
	w := recordedLoginFrom(r, office, officeName(0), password)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("unreadable limit: %d %v", w.Code, w.Header())
	}
	r, _, _ = officeRouter(t, 1, countFails{ratelimit.NewMemory()})
	wrongFrom(t, r, office, 2) // the answer stays the same when the count cannot be written
}

// Guesses sent at one moment may pass the hundred only by what already waits.
func TestWrongPasswordsSentAtOnce(t *testing.T) {
	cheapPasswords(t)
	r, _, _ := officeRouter(t, 1, nil)
	defer auth.ConfigurePasswordGate(1, 10*time.Second)()
	var checked atomic.Int64
	var wg sync.WaitGroup
	for i := range 300 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if loginFrom(r, office+":1", fmt.Sprintf("ghost%d", i), "wrong") == http.StatusUnauthorized {
				checked.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := checked.Load(); n > 300 {
		t.Fatalf("%d checked", n)
	}
	if code := loginFrom(r, office+":1", "one-more", "wrong"); checked.Load() >= wrongPasswordsPerAddress && code != http.StatusTooManyRequests {
		t.Fatalf("after %d wrong at once the next answered %d", checked.Load(), code)
	}
}

func TestAnOfficeSignsInAtTheSameMoment(t *testing.T) {
	r, _, password := officeRouter(t, 50, nil)
	defer auth.ConfigurePasswordGate(1, 10*time.Second)()
	var in atomic.Int64
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if loginFrom(r, office+":1", officeName(i), password) == http.StatusOK {
				in.Add(1)
			}
		}()
	}
	wg.Wait()
	if in.Load() != 50 {
		t.Fatalf("%d of 50 got in", in.Load())
	}
}

// waitUntil polls for a state of the line.
func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(deadline) {
			t.Fatal("never happened: " + what)
		}
		time.Sleep(time.Millisecond)
	}
}

// likeADatabase refuses what is asked for a request that has ended.
type likeADatabase struct{ ratelimit.Counter }

func (c likeADatabase) Refund(ctx context.Context, key string, windowStart time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Counter.Refund(ctx, key, windowStart)
}

// Over a real connection: who closes the page leaves the line, no password is
// checked, and neither the account nor the address is charged.
func TestWhoClosesThePageLeavesTheLine(t *testing.T) {
	r, _, password := officeRouter(t, 1, likeADatabase{ratelimit.NewMemory()})
	defer auth.ConfigurePasswordGate(1, 10*time.Second)()
	server := httptest.NewServer(r)
	defer server.Close()
	free := make(chan struct{})
	taken := make(chan struct{})
	go func() { _ = auth.RunInPasswordGate("holder", func() { close(taken); <-free }) }()
	<-taken

	var checks atomic.Int64
	original := verifyPassword
	verifyPassword = func(ctx context.Context, password, hash, client string) (bool, error) {
		matched, err := original(ctx, password, hash, client)
		if err == nil {
			checks.Add(1)
		}
		return matched, err
	}
	defer func() { verifyPassword = original }()

	for range defaultLoginAttempts + 2 {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+routeLogin, strings.NewReader(loginBody(officeName(0), "wrong")))
		done := make(chan struct{})
		go func() {
			defer close(done)
			if res, err := server.Client().Do(req); err == nil {
				res.Body.Close()
			}
		}()
		waitUntil(t, "joins the line", func() bool { return auth.PasswordGateWaiting() == 1 })
		cancel()
		<-done
		waitUntil(t, "leaves the line", func() bool { return auth.PasswordGateWaiting() == 0 })
	}
	close(free)
	if checks.Load() != 0 {
		t.Fatalf("%d passwords were checked for people who had gone", checks.Load())
	}
	waitUntil(t, "the right password gets in", func() bool {
		res, err := server.Client().Post(server.URL+routeLogin, "application/json", strings.NewReader(loginBody(officeName(0), password)))
		if err != nil {
			return false
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("the account was charged for them: %d", res.StatusCode)
		}
		return true
	})
}

func TestOneAccountMaySignInThirtyTimesAMinute(t *testing.T) {
	cheapPasswords(t)
	r, _, password := officeRouter(t, 2, nil)
	for i := range rightSignInsPerAccount {
		if code := loginFrom(r, office+":1", officeName(0), password); code != http.StatusOK {
			t.Fatalf("sign-in %d answered %d", i+1, code)
		}
	}
	w := recordedLoginFrom(r, office, officeName(0), password)
	retry, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if w.Code != http.StatusTooManyRequests || err != nil || retry < 1 || retry > int(rightSignInWindow.Seconds()) {
		t.Fatalf("past the limit: %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	if w.Header().Get("Set-Cookie") != "" {
		t.Fatal("a refused sign-in opened a session")
	}
	// The limit is for this account at this address: another address gets in.
	if code := loginFrom(r, "198.51.100.7:1", officeName(0), password); code != http.StatusOK {
		t.Fatalf("the same account from another address answered %d", code)
	}
	// A guesser is told what an account nobody has is told.
	for _, name := range []string{officeName(0), "nobody@example.test"} {
		if code := loginFrom(r, office+":1", name, "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("%s with a wrong password answered %d", name, code)
		}
	}
	if code := loginFrom(r, office+":1", officeName(1), password); code != http.StatusOK {
		t.Fatalf("another account answered %d", code)
	}
}

// Whoever knows only the password of an account with the second step on can
// never sign in, and must not keep its owner from doing so (EXC-1419).
func TestAStrangerWithThePasswordDoesNotKeepTheOwnerOut(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	for range 40 {
		recordedLoginFrom(f.r, "203.0.113.9", "mfauser", f.password)
	}
	in := 0
	for range 20 {
		w := recordedLoginFrom(f.r, "198.51.100.7", "mfauser", f.password)
		token, _ := decodeMFABody(t, w)["mfaToken"].(string)
		code, err := totp.Code(secret, f.clock)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" && f.secondStep(token, "code", code).Code == http.StatusOK {
			in++
		}
		f.clock = f.clock.Add(time.Minute)
	}
	if in != 20 {
		t.Fatalf("the owner signed in %d of 20 times", in)
	}
}

// One IPv6 network is one address here too, and the next network is another.
func TestTheSignInsOfAnAccountAreCountedByNetwork(t *testing.T) {
	cheapPasswords(t)
	r, _, password := officeRouter(t, 1, nil)
	for i := range rightSignInsPerAccount {
		if code := loginFrom(r, "[2001:db8:1:2::1]:1", officeName(0), password); code != http.StatusOK {
			t.Fatalf("sign-in %d answered %d", i+1, code)
		}
	}
	if code := loginFrom(r, "[2001:db8:1:2:ffff::9]:1", officeName(0), password); code != http.StatusTooManyRequests {
		t.Fatalf("the same network answered %d", code)
	}
	if code := loginFrom(r, "[2001:db8:1:3::1]:1", officeName(0), password); code != http.StatusOK {
		t.Fatalf("the next network answered %d", code)
	}
}

func TestRightPasswordsSentAtOnceOpenThirtySessions(t *testing.T) {
	r, h, password := officeRouter(t, 1, nil)
	// A current hash: renewing the fixture's older one is not what is tried here.
	current, err := auth.HashPassword(context.Background(), password)
	if err != nil {
		t.Fatal(err)
	}
	h.userStore.(*mockUserStore).users["u0"].PasswordHash = current
	var opened, refused atomic.Int64
	var wg sync.WaitGroup
	for range 2 * rightSignInsPerAccount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch loginFrom(r, office+":1", officeName(0), password) {
			case http.StatusOK:
				opened.Add(1)
			case http.StatusTooManyRequests:
				refused.Add(1)
			}
		}()
	}
	wg.Wait()
	if opened.Load() > rightSignInsPerAccount || refused.Load() == 0 {
		t.Fatalf("%d sessions opened, %d refused", opened.Load(), refused.Load())
	}
}

// cannotCountRight reads and counts everything but the right sign-ins.
type cannotCountRight struct{ ratelimit.Counter }

func (c cannotCountRight) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	if strings.HasPrefix(key, "signin-right") {
		return ratelimit.Result{}, errors.New("store away")
	}
	return c.Counter.Take(ctx, key, limit, window)
}

func TestASignInThatCannotBeCountedIsRefused(t *testing.T) {
	r, _, password := officeRouter(t, 1, cannotCountRight{ratelimit.NewMemory()})
	w := recordedLoginFrom(r, office, officeName(0), password)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("answered %d, cookie %q", w.Code, w.Header().Get("Set-Cookie"))
	}
}

// hangUpCounter fails a count made with a context that has ended, as a real store does.
type hangUpCounter struct{ ratelimit.Counter }

func (c hangUpCounter) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	if err := ctx.Err(); err != nil {
		return ratelimit.Result{}, err
	}
	return c.Counter.Take(ctx, key, limit, window)
}

func TestACallerWhoHangsUpStillPaysForAWrongPassword(t *testing.T) {
	_, h, _ := officeRouter(t, 1, hangUpCounter{ratelimit.NewMemory()})
	gone, hangUp := context.WithCancel(context.Background())
	hangUp()
	for range wrongPasswordsPerAddress {
		h.countWrong(gone, office)
	}
	if h.mayGuess(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, routeLogin, nil), office) {
		t.Fatal("wrong passwords of a caller who hung up were not counted")
	}
}

// The line takes addresses in turn only if it is told who is calling.
func TestTheLineIsToldTheCallersNetwork(t *testing.T) {
	r, _, password := officeRouter(t, 1, nil)
	var told []string
	original := verifyPassword
	t.Cleanup(func() { verifyPassword = original })
	verifyPassword = func(ctx context.Context, given, hash, address string) (bool, error) {
		told = append(told, address)
		return original(ctx, given, hash, address)
	}
	loginFrom(r, "203.0.113.9:1", officeName(0), password)
	loginFrom(r, "[2001:db8:1:2::77]:1", "nobody@example.test", "wrong")
	want := []string{"203.0.113.9", loginAddress("2001:db8:1:2::77")}
	if len(told) != 2 || told[0] != want[0] || told[1] != want[1] {
		t.Fatalf("the line was told %q, want %q", told, want)
	}
}
