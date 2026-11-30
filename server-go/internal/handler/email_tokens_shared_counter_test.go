package handler

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/go-chi/chi/v5"
)

const (
	sharedMailAddress = "dev@example.com"
	sharedMailBody    = `{"email":"dev@example.com"}`
	resendRoute       = "/verify/resend"
)

func mailReplica(counter ratelimit.Counter, sender *recordingSender, users *mockUserStore) chi.Router {
	return mailReplicaWith(counter, sender, users, newFakeVerificationStore())
}

func mailReplicaWith(counter ratelimit.Counter, sender *recordingSender, users *mockUserStore, links *fakeVerificationStore) chi.Router {
	tokens := NewEmailTokensHandler(nil, sender, users, testStudioURL, "")
	tokens.SetRateCounter(counter)
	tokens.SetVerifier(NewEmailVerifier(links, sender, testStudioURL, ""))
	tokens.runInBackground = func(f func()) { f() }
	r := chi.NewRouter()
	tokens.Routes(r)
	return r
}

// Three mails per address per hour is the budget; two replicas must not make it six.
func TestMailPerAddressBudgetHoldsAcrossTwoReplicas(t *testing.T) {
	counter := ratelimit.NewMemory()
	sender := &recordingSender{}
	users := newMockUserStore()
	users.users["u1"] = testHuman("u1", sharedMailAddress)
	links := newFakeVerificationStore()
	links.users["u1"] = sharedMailAddress
	replicas := []chi.Router{mailReplicaWith(counter, sender, users, links), mailReplicaWith(counter, sender, users, links)}
	for i := 0; i < 5; i++ {
		if w := doRequest(replicas[i%2], "POST", resendRoute, sharedMailBody); w.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i, w.Code)
		}
	}
	if len(sender.sent) != 3 {
		t.Fatalf("3 mails to one address across 2 replicas, got %d", len(sender.sent))
	}
}

// Five public sends per client per hour, whichever replica answers.
func TestMailPerClientBudgetHoldsAcrossTwoReplicas(t *testing.T) {
	counter := ratelimit.NewMemory()
	sender := &recordingSender{}
	users := newMockUserStore()
	replicas := []chi.Router{mailReplica(counter, sender, users), mailReplica(counter, sender, users)}
	limited := 0
	for i := 0; i < 10; i++ {
		body := fmt.Sprintf(`{"email":"nobody%d@example.com"}`, i)
		if doRequest(replicas[i%2], "POST", resendRoute, body).Code == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 5 {
		t.Fatalf("5 of 10 requests from one client should be limited, got %d", limited)
	}
}

// With the counter down the public sends are refused and no mail leaves.
func TestMailFailsClosedWhenTheCounterIsDown(t *testing.T) {
	sender := &recordingSender{}
	users := newMockUserStore()
	users.users["u1"] = testHuman("u1", sharedMailAddress)
	links := newFakeVerificationStore()
	links.users["u1"] = sharedMailAddress
	r := mailReplicaWith(unreadableCounter{}, sender, users, links)
	if w := doRequest(r, "POST", resendRoute, sharedMailBody); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("a send that cannot be counted must not happen: %d mails", len(sender.sent))
	}
}

// Behind the per-client limit, an address budget that cannot be counted sends nothing either.
func TestMailAddressBudgetFailsClosedWhenOnlyItsCounterIsDown(t *testing.T) {
	sender := &recordingSender{}
	users := newMockUserStore()
	users.users["u1"] = testHuman("u1", sharedMailAddress)
	links := newFakeVerificationStore()
	links.users["u1"] = sharedMailAddress
	tokens := NewEmailTokensHandler(nil, sender, users, testStudioURL, "")
	tokens.SetVerifier(NewEmailVerifier(links, sender, testStudioURL, ""))
	tokens.addressLimit = ratelimit.NewLimiter(unreadableCounter{}, "mail-address", 3, publicSendWindow)
	tokens.runInBackground = func(f func()) { f() }
	r := chi.NewRouter()
	tokens.Routes(r)
	if w := doRequest(r, "POST", resendRoute, sharedMailBody); w.Code != http.StatusOK {
		t.Fatalf("the answer must not reveal the limit: %d", w.Code)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("mail went out with its budget unreadable: %d", len(sender.sent))
	}
}

func testHuman(id, address string) *domain.User {
	return &domain.User{ID: id, Username: id, Email: address, Active: true, Kind: domain.UserKindHuman}
}
