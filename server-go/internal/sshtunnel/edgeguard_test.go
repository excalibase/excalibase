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
// place; aged users are what the test sets per network.
type memEdgeStore struct {
	mu          sync.Mutex
	failures    map[string]int64
	aged        map[string]int64
	activeUsers int64
	placed      []string
	active      map[string]bool
	failFacts   bool
	failAdd     bool
	block       bool
	blockJudge  bool
	slowAdd     time.Duration
	factReads   int
	activeReads int
	inForceRead int
}

func newMemEdgeStore() *memEdgeStore {
	return &memEdgeStore{failures: map[string]int64{}, aged: map[string]int64{}, active: map[string]bool{}}
}

func (m *memEdgeStore) AddFailures(ctx context.Context, failures map[netip.Prefix]int64, _ time.Time, _ time.Duration) (map[netip.Prefix]int64, error) {
	m.mu.Lock()
	block, slow := m.block, m.slowAdd
	m.mu.Unlock()
	if block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := waitOrCancel(ctx, slow); err != nil {
		return nil, err
	}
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

func (m *memEdgeStore) BanInForce(ctx context.Context, network netip.Prefix, _ time.Time) (bool, error) {
	m.mu.Lock()
	blockJudge := m.blockJudge
	m.mu.Unlock()
	if blockJudge {
		<-ctx.Done()
		return false, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inForceRead++
	if m.failFacts {
		return false, errStoreDown
	}
	return m.active[network.String()], nil
}

func (m *memEdgeStore) AgedUsers(_ context.Context, network netip.Prefix, _ time.Time, _ domain.SSHEdgeBanRules) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.factReads++
	if m.failFacts {
		return 0, errStoreDown
	}
	return m.aged[network.String()], nil
}

func (m *memEdgeStore) ActiveUsers(context.Context, time.Time, time.Duration) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeReads++
	return m.activeUsers, nil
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

func (m *memEdgeStore) failureCount(network string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.failures[network]
}

// waitOrCancel takes d like a slow database write, failing as the driver does
// when ctx ends first.
func waitOrCancel(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *memEdgeStore) bans() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.placed...)
}

// testJudgeWithin bounds judging well past any test's work.
const testJudgeWithin = time.Minute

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
	result, err := guard.Observe(ctx, []AuthEvent{failedEvent("203.0.113.7", 9)}, testJudgeWithin)
	if err != nil || result.Placed != 0 || len(store.bans()) != 0 {
		t.Fatalf("9 failures: %+v, %v, bans %v", result, err, store.bans())
	}
	if store.factReads != 0 {
		t.Fatalf("an address below the threshold cost %d login reads", store.factReads)
	}
	result, err = guard.Observe(ctx, []AuthEvent{failedEvent("203.0.113.7", 1)}, testJudgeWithin)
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
	_, err := guard.Observe(context.Background(), []AuthEvent{failedEvent("2001:db8:1:2::1", 6), failedEvent("2001:db8:1:2::ff", 4)}, testJudgeWithin)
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
	if _, err := guard.Observe(context.Background(), []AuthEvent{pre, churn}, testJudgeWithin); err != nil {
		t.Fatal(err)
	}
	if got := store.bans(); len(got) != 0 {
		t.Fatalf("a dropped connection or a churn suspension banned an address: %v", got)
	}
}

func TestEdgeGuard_SkipsWhatTheRulesSpare(t *testing.T) {
	store := newMemEdgeStore()
	store.aged["203.0.113.8/32"] = 1
	store.aged["203.0.113.9/32"] = 5
	store.activeUsers = 10
	guard := newGuard(t, store)
	result, err := guard.Observe(context.Background(), []AuthEvent{
		failedEvent("198.51.100.4", 500), failedEvent("10.42.0.9", 500), failedEvent("203.0.113.8", 50), failedEvent("203.0.113.9", 500)}, testJudgeWithin)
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

func TestEdgeGuard_AnActiveBanIsNotPlacedAgainNorJudged(t *testing.T) {
	store := newMemEdgeStore()
	guard := newGuard(t, store)
	ctx := context.Background()
	for range 3 {
		if _, err := guard.Observe(ctx, []AuthEvent{failedEvent("203.0.113.7", 20)}, testJudgeWithin); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.bans(); len(got) != 1 {
		t.Fatalf("bans %v, want one", got)
	}
	if store.factReads != 1 {
		t.Fatalf("an address already banned cost %d login reads, want only the first", store.factReads)
	}
}

// The review's attack on PR 1003, end to end through the guard: accounts whose
// keys are new buy nothing, and aged ones buy only their exemptions.
func TestEdgeGuard_AccountsCannotBuyAnUnbannableAddress(t *testing.T) {
	for name, aged := range map[string]int64{"fresh keys": 0, "aged keys": 3} {
		store := newMemEdgeStore()
		store.aged["203.0.113.7/32"], store.activeUsers = aged, 3
		guard := newGuard(t, store)
		result, err := guard.Observe(context.Background(), []AuthEvent{failedEvent("203.0.113.7", 100_000)}, testJudgeWithin)
		if err != nil || result.Placed != 1 {
			t.Errorf("%s: 100000 failures from the attackers' address: %+v, %v; want a ban", name, result, err)
		}
	}
}

// Never-banned addresses cost no read; the platform-wide count is read at most
// once per observation, and only for an address the guard could spare.
func TestEdgeGuard_ReadsOnlyWhatTheJudgementNeeds(t *testing.T) {
	store := newMemEdgeStore()
	store.aged["203.0.113.7/32"], store.aged["203.0.113.8/32"], store.aged["203.0.113.9/32"] = 3, 4, 1
	store.activeUsers = 100
	guard := newGuard(t, store)
	_, err := guard.Observe(context.Background(), []AuthEvent{failedEvent("198.51.100.4", 50), failedEvent("10.0.0.1", 50),
		failedEvent("203.0.113.7", 50), failedEvent("203.0.113.8", 50), failedEvent("203.0.113.9", 50)}, testJudgeWithin)
	if err != nil {
		t.Fatal(err)
	}
	if store.inForceRead != 3 || store.factReads != 3 {
		t.Fatalf("never-banned addresses were read: %d ban reads, %d login reads, want 3 each", store.inForceRead, store.factReads)
	}
	if store.activeReads != 1 {
		t.Fatalf("active users read %d times, want once", store.activeReads)
	}
	quiet := newMemEdgeStore()
	quiet.aged["203.0.113.7/32"] = 2
	if _, err := newGuard(t, quiet).Observe(context.Background(), []AuthEvent{failedEvent("203.0.113.7", 50)}, testJudgeWithin); err != nil {
		t.Fatal(err)
	}
	if quiet.activeReads != 0 {
		t.Fatal("active users were read for an address with too few aged users to be guarded")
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
		_, err := guard.Observe(context.Background(), []AuthEvent{failedEvent("203.0.113.7", 50)}, testJudgeWithin)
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

// Judging runs inside the report, so it is bounded: a slow database costs the
// report at most the guard's budget and the events are still stored.
func TestReport_AStuckGuardIsCutOffAndTheReportStored(t *testing.T) {
	cfg := roomy()
	cfg.EdgeObserveTimeout = 50 * time.Millisecond
	r := newRig(t, cfg)
	r.edge.blockJudge = true
	event := goodEvent()
	event.Count = 10
	started := time.Now()
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("the report waited %s on a stuck guard", took)
	}
	if len(r.store.eventList()) != 1 {
		t.Fatal("the events were not stored")
	}
	if got := r.edge.failureCount(clientAddr + "/32"); got != 10 {
		t.Fatalf("counted %d failed logins, want 10", got)
	}
}

// The bound is on judging only: a count slower than it is still written, so
// the next report can judge the address (review of PR 1003, Low 3).
func TestReport_ASlowCountIsNotCutOffByTheJudgingBound(t *testing.T) {
	cfg := roomy()
	cfg.EdgeObserveTimeout = 20 * time.Millisecond
	r := newRig(t, cfg)
	r.edge.slowAdd = 100 * time.Millisecond
	event := goodEvent()
	event.Count = 4
	if _, err := r.svc.Report(context.Background(), Report{Events: []AuthEvent{event}}); err != nil {
		t.Fatal(err)
	}
	if got := r.edge.failureCount(clientAddr + "/32"); got != 4 {
		t.Fatalf("counted %d failed logins, want 4", got)
	}
}

func TestDefaultConfigBoundsTheGuard(t *testing.T) {
	if got := DefaultConfig().EdgeObserveTimeout; got <= 0 || got > 5*time.Second {
		t.Fatalf("edge observe timeout = %s, want a bound well inside the bastion's 10s send", got)
	}
}
