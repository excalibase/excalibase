package sshtunnel

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// memEdgeStore sums failures per network and records the bans it is asked to
// place; facts are what the test sets per network.
type memEdgeStore struct {
	mu        sync.Mutex
	failures  map[string]int64
	facts     map[string]domain.SSHEdgeFacts
	placed    []string
	active    map[string]bool
	failFacts bool
	failAdd   bool
	factReads int
}

func newMemEdgeStore() *memEdgeStore {
	return &memEdgeStore{failures: map[string]int64{}, facts: map[string]domain.SSHEdgeFacts{}, active: map[string]bool{}}
}

func (m *memEdgeStore) AddFailures(_ context.Context, failures map[netip.Prefix]int64, _ time.Time, _ time.Duration) (map[netip.Prefix]int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failAdd {
		return nil, errStoreDown
	}
	sums := map[netip.Prefix]int64{}
	for network, count := range failures {
		m.failures[network.String()] += count
		sums[network] = m.failures[network.String()]
	}
	return sums, nil
}

func (m *memEdgeStore) LoginFacts(_ context.Context, network netip.Prefix, _ time.Time, _ domain.SSHEdgeBanRules) (domain.SSHEdgeFacts, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.factReads++
	if m.failFacts {
		return domain.SSHEdgeFacts{}, errStoreDown
	}
	return m.facts[network.String()], nil
}

func (m *memEdgeStore) PlaceEdgeBan(_ context.Context, network netip.Prefix, _ string, _ time.Time, _ domain.SSHEdgeBanRules) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active[network.String()] {
		return false, nil
	}
	m.active[network.String()] = true
	m.placed = append(m.placed, network.String())
	return true, nil
}

func (m *memEdgeStore) bans() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.placed...)
}

func failedEvent(ip string, count int) AuthEvent {
	return AuthEvent{At: time.Now().Truncate(time.Minute), Outcome: OutcomeAuthFailed, Reason: "no_login", ClientIP: ip, Count: count}
}

func newGuard(t *testing.T, store EdgeStore) *EdgeGuard {
	t.Helper()
	rules := domain.DefaultSSHEdgeBanRules()
	rules.NeverBan = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	guard, err := NewEdgeGuard(store, rules)
	if err != nil {
		t.Fatal(err)
	}
	return guard
}

func TestEdgeGuard_BansAnAddressAtTheThreshold(t *testing.T) {
	store := newMemEdgeStore()
	guard := newGuard(t, store)
	ctx := context.Background()
	result, err := guard.Observe(ctx, []AuthEvent{failedEvent("203.0.113.7", 9)})
	if err != nil || result.Placed != 0 || len(store.bans()) != 0 {
		t.Fatalf("9 failures: %+v, %v, bans %v", result, err, store.bans())
	}
	if store.factReads != 0 {
		t.Fatalf("an address below the threshold cost %d login reads", store.factReads)
	}
	result, err = guard.Observe(ctx, []AuthEvent{failedEvent("203.0.113.7", 1)})
	if err != nil || result.Placed != 1 {
		t.Fatalf("10th failure: %+v, %v", result, err)
	}
	if got := store.bans(); len(got) != 1 || got[0] != "203.0.113.7/32" {
		t.Fatalf("bans %v", got)
	}
}

// An IPv6 host owns its /64, so its failures are summed and banned there.
func TestEdgeGuard_SumsAndBansIPv6ByItsSlash64(t *testing.T) {
	store := newMemEdgeStore()
	guard := newGuard(t, store)
	_, err := guard.Observe(context.Background(), []AuthEvent{failedEvent("2001:db8:1:2::1", 6), failedEvent("2001:db8:1:2::ff", 4)})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.bans(); len(got) != 1 || got[0] != "2001:db8:1:2::/64" {
		t.Fatalf("bans %v", got)
	}
}

func TestEdgeGuard_CountsOnlyFailedLogins(t *testing.T) {
	store := newMemEdgeStore()
	guard := newGuard(t, store)
	pre := failedEvent("203.0.113.7", 50)
	pre.Outcome = OutcomePreAuthRefused
	churn := failedEvent("203.0.113.7", 50)
	churn.Outcome, churn.KeyID = OutcomeKeyChurn, keyX
	if _, err := guard.Observe(context.Background(), []AuthEvent{pre, churn}); err != nil {
		t.Fatal(err)
	}
	if got := store.bans(); len(got) != 0 {
		t.Fatalf("a dropped connection or a churn suspension banned an address: %v", got)
	}
}

func TestEdgeGuard_SkipsWhatTheRulesSpare(t *testing.T) {
	store := newMemEdgeStore()
	store.facts["203.0.113.8/32"] = domain.SSHEdgeFacts{QualifyingLogin: true}
	store.facts["203.0.113.9/32"] = domain.SSHEdgeFacts{NetworkLogins: 50, NetworkUsers: 5, TotalLogins: 100}
	guard := newGuard(t, store)
	result, err := guard.Observe(context.Background(), []AuthEvent{
		failedEvent("198.51.100.4", 500), failedEvent("10.42.0.9", 500), failedEvent("203.0.113.8", 50), failedEvent("203.0.113.9", 500)})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.bans(); len(got) != 0 {
		t.Fatalf("spared addresses were banned: %v", got)
	}
	want := map[domain.SSHEdgeSkip]int{domain.SSHEdgeSkipNeverBan: 2, domain.SSHEdgeSkipExempt: 1, domain.SSHEdgeSkipGuard: 1}
	for skip, n := range want {
		if result.Skipped[skip] != n {
			t.Errorf("skipped %s = %d, want %d (all: %v)", skip, result.Skipped[skip], n, result.Skipped)
		}
	}
}

func TestEdgeGuard_AnActiveBanIsNotPlacedAgain(t *testing.T) {
	store := newMemEdgeStore()
	guard := newGuard(t, store)
	ctx := context.Background()
	for range 3 {
		if _, err := guard.Observe(ctx, []AuthEvent{failedEvent("203.0.113.7", 20)}); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.bans(); len(got) != 1 {
		t.Fatalf("bans %v, want one", got)
	}
}

func TestEdgeGuard_AStoreErrorIsReturnedAndBansNothing(t *testing.T) {
	for name, spoil := range map[string]func(*memEdgeStore){
		"count": func(m *memEdgeStore) { m.failAdd = true },
		"facts": func(m *memEdgeStore) { m.failFacts = true },
	} {
		store := newMemEdgeStore()
		spoil(store)
		guard := newGuard(t, store)
		_, err := guard.Observe(context.Background(), []AuthEvent{failedEvent("203.0.113.7", 50)})
		if !errors.Is(err, errStoreDown) {
			t.Errorf("%s: error %v, want the store's", name, err)
		}
		if got := store.bans(); len(got) != 0 {
			t.Errorf("%s: banned %v without the facts", name, got)
		}
	}
}

func TestNewEdgeGuard_RefusesAMissingStoreOrBrokenRules(t *testing.T) {
	if _, err := NewEdgeGuard(nil, domain.DefaultSSHEdgeBanRules()); err == nil {
		t.Fatal("a guard with no store was built")
	}
	broken := domain.DefaultSSHEdgeBanRules()
	broken.Threshold = 0
	if _, err := NewEdgeGuard(newMemEdgeStore(), broken); err == nil {
		t.Fatal("a guard with a zero threshold was built")
	}
}

// The report feeds failed logins to the guard; a guard that fails does not
// lose the report it rides on.
func TestReport_FeedsFailedLoginsToTheGuard(t *testing.T) {
	r := newRig(t, roomy())
	event := goodEvent()
	event.Count = 10
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatal(err)
	}
	if got := r.edge.bans(); len(got) != 1 || got[0] != clientAddr+"/32" {
		t.Fatalf("bans %v", got)
	}
	r.edge.failAdd = true
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatalf("a failing guard refused the report: %v", err)
	}
	if len(r.store.eventList()) != 2 {
		t.Fatal("the events were not stored")
	}
}

// A churn suspension is the bastion's to report, for one key only: it names
// the key and never a user.
func TestReport_TakesAChurnSuspensionThatNamesItsKey(t *testing.T) {
	r := newRig(t, roomy())
	churn := goodEvent()
	churn.Outcome, churn.Reason, churn.Count = OutcomeKeyChurn, "churn", 1
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{churn}}); err != nil {
		t.Fatal(err)
	}
	churn.KeyID = ""
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{churn}}); !errors.Is(err, ErrBadReport) {
		t.Fatalf("a churn suspension with no key: %v", err)
	}
}
