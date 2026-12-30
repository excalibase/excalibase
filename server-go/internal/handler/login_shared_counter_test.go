package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/go-chi/chi/v5"
)

// sharedCounterReplica is one replica's sign-in handler over a counter other replicas also use.
func sharedCounterReplica(t *testing.T, counter ratelimit.Counter) (chi.Router, string, string) {
	t.Helper()
	us := newMockUserStore()
	password := testutil.FixturePassword("carol-shared")
	now := time.Now()
	us.users["u1"] = &domain.User{
		ID: "u1", Username: "carol@example.test", PasswordHash: testutil.FixtureVerifiableHash(password),
		Active: true, EmailVerifiedAt: &now, CreatedAt: &now,
	}
	h := NewAuthHandler(us, newMockTokenStore())
	h.SetRateCounter(counter)
	r := chi.NewRouter()
	r.Post(routeLogin, h.Login)
	return r, "carol@example.test", password
}

// Five guesses per account and address is the budget; two replicas must not make it ten.
func TestLoginBudgetHoldsAcrossTwoReplicas(t *testing.T) {
	counter := ratelimit.NewMemory()
	replicaA, user, _ := sharedCounterReplica(t, counter)
	replicaB, _, _ := sharedCounterReplica(t, counter)
	refused := 0
	for i := 0; i < 10; i++ {
		replica := replicaA
		if i%2 == 1 {
			replica = replicaB
		}
		if doRequest(replica, "POST", routeLogin, loginBody(user, "wrong")).Code == http.StatusTooManyRequests {
			refused++
		}
	}
	if refused != 5 {
		t.Fatalf("5 of 10 guesses should be refused whichever replica takes them, got %d", refused)
	}
}

type unreadableCounter struct{}

var errCounterUnreadable = errors.New("counter unreadable")

func (c unreadableCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (unreadableCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errCounterUnreadable
}
func (unreadableCounter) Refund(context.Context, string, time.Time) error { return nil }
func (unreadableCounter) Clear(context.Context, ...string) error          { return nil }

// With the counter down a sign-in is refused, even with the right password: guesses stay bounded.
func TestLoginFailsClosedWhenTheCounterIsDown(t *testing.T) {
	r, user, password := sharedCounterReplica(t, unreadableCounter{})
	w := doRequest(r, "POST", routeLogin, loginBody(user, password))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d %v, want 503 with Retry-After", w.Code, w.Header())
	}
}

// failsFor makes only the counts whose key starts with prefix unreadable.
type failsFor struct {
	ratelimit.Counter
	prefix string
}

func (f failsFor) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	if strings.HasPrefix(key, f.prefix) {
		return ratelimit.Result{}, errCounterUnreadable
	}
	return f.Counter.Take(ctx, key, limit, window)
}

// Each of the two sign-in counters is a gate of its own: with either unreadable the right password waits.
func TestLoginFailsClosedWhenEitherSignInCounterIsDown(t *testing.T) {
	for _, prefix := range []string{"loginguard|", "slowdown|"} {
		t.Run(prefix, func(t *testing.T) {
			r, user, password := sharedCounterReplica(t, failsFor{Counter: ratelimit.NewMemory(), prefix: prefix})
			if w := doRequest(r, "POST", routeLogin, loginBody(user, password)); w.Code != http.StatusServiceUnavailable {
				t.Fatalf("got %d, want 503", w.Code)
			}
		})
	}
}

// A sign-in refused because the account counter failed never checked a password, so it
// must give its address attempt back: five such refusals leave the budget of five whole.
func TestLoginGivesBackTheAddressAttemptWhenTheAccountCounterFails(t *testing.T) {
	memory := ratelimit.NewMemory()
	broken := &switchableFailure{Counter: memory, prefix: "slowdown|"}
	broken.down.Store(true)
	r, user, password := sharedCounterReplica(t, broken)
	for i := 0; i < defaultLoginAttempts+2; i++ {
		if w := doRequest(r, "POST", routeLogin, loginBody(user, password)); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("refusal %d: %d", i, w.Code)
		}
	}
	broken.down.Store(false)
	if w := doRequest(r, "POST", routeLogin, loginBody(user, password)); w.Code != http.StatusOK {
		t.Fatalf("the refusals spent the address's budget: %d", w.Code)
	}
}

type switchableFailure struct {
	ratelimit.Counter
	prefix string
	down   atomic.Bool
}

func (s *switchableFailure) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	if s.down.Load() && strings.HasPrefix(key, s.prefix) {
		return ratelimit.Result{}, errCounterUnreadable
	}
	return s.Counter.Take(ctx, key, limit, window)
}

// A name longer than any account's is no account: refused like a wrong password, before it is
// looked up or counted, so what a flood types never becomes a key.
func TestLoginRefusesAnOversizedNameAsInvalidCredentials(t *testing.T) {
	counter := &recordingCounter{Counter: ratelimit.NewMemory()}
	r, _, password := sharedCounterReplica(t, counter)
	w := doRequest(r, "POST", routeLogin, loginBody(strings.Repeat("n", maxLoginNameBytes+1), password))
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "invalid credentials") {
		t.Fatalf("got %d %s, want the normal invalid-credentials answer", w.Code, w.Body.String())
	}
	if counter.takes.Load() != 0 {
		t.Fatalf("an oversized name reached the counters %d times", counter.takes.Load())
	}
	if w := doRequest(r, "POST", routeLogin, loginBody(strings.Repeat("n", maxLoginNameBytes), password)); w.Code != http.StatusUnauthorized {
		t.Fatalf("a name at the limit is an ordinary unknown name: %d", w.Code)
	}
}

type recordingCounter struct {
	ratelimit.Counter
	takes atomic.Int64
}

func (r *recordingCounter) Take(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	r.takes.Add(1)
	return r.Counter.Take(ctx, key, limit, window)
}
