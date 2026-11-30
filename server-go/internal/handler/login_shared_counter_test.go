package handler

import (
	"context"
	"errors"
	"net/http"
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

func (unreadableCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	return ratelimit.Result{}, errCounterUnreadable
}
func (unreadableCounter) Refund(context.Context, string) error   { return nil }
func (unreadableCounter) Clear(context.Context, ...string) error { return nil }

// With the counter down a sign-in is refused, even with the right password: guesses stay bounded.
func TestLoginFailsClosedWhenTheCounterIsDown(t *testing.T) {
	r, user, password := sharedCounterReplica(t, unreadableCounter{})
	w := doRequest(r, "POST", routeLogin, loginBody(user, password))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d %v, want 503 with Retry-After", w.Code, w.Header())
	}
}
