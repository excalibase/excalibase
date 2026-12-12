package sshtunnel

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestNewService_RefusesMissingParts(t *testing.T) {
	d, store, counter := newDecider(), newMemStore(), ratelimit.NewMemory()
	guard := newGuard(t, newMemEdgeStore())
	cases := map[string]func() (*Service, error){
		"authorizer": func() (*Service, error) { return NewService(nil, d, counter, store, guard, DefaultConfig()) },
		"owners":     func() (*Service, error) { return NewService(d, nil, counter, store, guard, DefaultConfig()) },
		"counter":    func() (*Service, error) { return NewService(d, d, nil, store, guard, DefaultConfig()) },
		"store":      func() (*Service, error) { return NewService(d, d, counter, nil, guard, DefaultConfig()) },
		"guard":      func() (*Service, error) { return NewService(d, d, counter, store, nil, DefaultConfig()) },
	}
	for name, build := range cases {
		if svc, err := build(); err == nil || svc != nil {
			t.Errorf("built without the %s: %v %v", name, svc, err)
		}
	}
}

func TestOpen_AnAllowedOpenHasItsSessionRowWrittenBeforeTheAnswer(t *testing.T) {
	r := newRig(t, roomy())
	got := r.open(keyX, projectP)
	if !got.Allow || !ValidSessionID(got.SessionID) || got.InternalHost == "" {
		t.Fatalf("got %+v", got)
	}
	r.store.mu.Lock()
	row, ok := r.store.sessions[got.SessionID]
	r.store.mu.Unlock()
	if !ok {
		t.Fatal("allowed with no session row")
	}
	want := Session{ID: got.SessionID, KeyID: keyX, Fingerprint: fpX, UserID: userX, ProjectID: projectP,
		Engine: domain.SSHEnginePostgres, Port: domain.SSHPortPostgres, ClientIP: clientAddr}
	if row.Session != want {
		t.Fatalf("row %+v, want %+v", row.Session, want)
	}
}

func TestOpen_ARefusedOpenWritesNoSessionAndRecordsWhoWasRefused(t *testing.T) {
	r := newRig(t, roomy())
	r.decider.refuseFrom(keyX, projectP, domain.SSHDenySwitchOff)
	got := r.open(keyX, projectP)
	if got.Allow || got.Reason != domain.SSHDenySwitchOff || got.SessionID != "" || got.InternalHost != "" {
		t.Fatalf("got %+v", got)
	}
	if r.store.sessionCount() != 0 {
		t.Fatal("a refused open wrote a session")
	}
	if err := r.svc.FlushRefusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	events := r.store.eventList()
	if len(events) != 1 {
		t.Fatalf("events %+v", events)
	}
	event := events[0]
	if event.Outcome != OutcomeOpenRefused || event.Reason != string(domain.SSHDenySwitchOff) || event.KeyID != keyX ||
		event.UserID != userX || event.ClientIP != clientAddr || event.Count != 1 || event.At.IsZero() {
		t.Fatalf("event %+v", event)
	}
	if r.store.capCalled != roomy().AuthEventsPerMinute {
		t.Fatalf("the refusal was recorded past the per-minute cap: %d", r.store.capCalled)
	}
}

func TestOpen_AnUnknownKeyIsRefusedBeforeAnyDecision(t *testing.T) {
	r := newRig(t, roomy())
	got := r.open("sshk_ffffffffffffffffffffffffffffffff", projectP)
	if got.Allow || got.Reason != domain.SSHDenyForbidden {
		t.Fatalf("got %+v", got)
	}
	if r.decider.calls() != 0 {
		t.Fatal("an unknown key reached the authorizer")
	}
}

func TestOpen_AKeyOwnerThatCannotBeReadFailsClosed(t *testing.T) {
	d, store := newDecider(), newMemStore()
	svc, err := NewService(d, brokenOwners{}, ratelimit.NewMemory(), store, newGuard(t, newMemEdgeStore()), roomy())
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Open(context.Background(), openReq(keyX, projectP)); got.Allow || got.Reason != domain.SSHDenyUnavailable {
		t.Fatalf("got %+v", got)
	}
}

func TestOpen_ASessionThatCannotBeWrittenRefusesTheOpenAndGivesItsBudgetBack(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerUser = 1
	r := newRig(t, cfg)
	r.store.failOpen = true
	if got := r.open(keyX, projectP); got.Allow || got.Reason != domain.SSHDenyUnavailable || got.SessionID != "" {
		t.Fatalf("got %+v", got)
	}
	r.store.mu.Lock()
	r.store.failOpen = false
	r.store.mu.Unlock()
	if got := r.open(keyX, projectP); !got.Allow {
		t.Fatalf("the failed open kept its budget: %+v", got)
	}
}

// The per-user limit refuses user X at the limit while user Y still opens.
func TestOpen_PerUserLimitRefusesXWhileYStillOpens(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerUser = 2
	r := newRig(t, cfg)
	for i := range 2 {
		if got := r.open(keyX, projectP); !got.Allow {
			t.Fatalf("open %d: %+v", i, got)
		}
	}
	if got := r.open(keyX2, projectQ); got.Allow || got.Reason != domain.SSHDenyRateLimited {
		t.Fatalf("X over the per-user limit, through another key and project: %+v", got)
	}
	if got := r.open(keyY, projectP); !got.Allow {
		t.Fatalf("Y was refused because of X: %+v", got)
	}
	if r.store.sessionCount() != 3 {
		t.Fatalf("sessions %d", r.store.sessionCount())
	}
}

func TestOpen_PerProjectLimitRefusesPWhileQStillOpens(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerProject = 2
	r := newRig(t, cfg)
	r.open(keyX, projectP)
	r.open(keyY, projectP)
	if got := r.open(keyY, projectP); got.Allow || got.Reason != domain.SSHDenyRateLimited {
		t.Fatalf("P over its limit: %+v", got)
	}
	if got := r.open(keyY, projectQ); !got.Allow {
		t.Fatalf("Q was refused because of P: %+v", got)
	}
}

func TestOpen_PerKeyLimitRefusesThatKeyOnly(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerKey = 1
	r := newRig(t, cfg)
	r.open(keyX, projectP)
	if got := r.open(keyX, projectQ); got.Allow || got.Reason != domain.SSHDenyRateLimited {
		t.Fatalf("key over its limit: %+v", got)
	}
	if got := r.open(keyX2, projectP); !got.Allow {
		t.Fatalf("the user's other key was refused: %+v", got)
	}
}

// The platform-wide backstop refuses new opens; it never drops a row.
func TestOpen_TheTotalBackstopRefusesNewOpens(t *testing.T) {
	cfg := roomy()
	cfg.Limits.Total = 2
	r := newRig(t, cfg)
	r.open(keyX, projectP)
	r.open(keyY, projectQ)
	if got := r.open(keyY, projectP); got.Allow || got.Reason != domain.SSHDenyRateLimited {
		t.Fatalf("over the backstop: %+v", got)
	}
	if r.store.sessionCount() != 2 {
		t.Fatalf("sessions %d", r.store.sessionCount())
	}
}

// A refusal by one budget gives back what the others already counted.
func TestOpen_ARefusedBudgetGivesBackTheOthers(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerKey, cfg.Limits.PerUser, cfg.Limits.PerProject = 1, 1, 1
	r := newRig(t, cfg)
	r.open(keyY, projectP)
	if got := r.open(keyX, projectP); got.Allow {
		t.Fatalf("P over its limit: %+v", got)
	}
	if got := r.open(keyX, projectQ); !got.Allow {
		t.Fatalf("the refused open spent the key's or the user's budget: %+v", got)
	}
}

func TestOpen_ACounterThatCannotCountFailsClosed(t *testing.T) {
	d, store := newDecider(), newMemStore()
	svc, err := NewService(d, d, failingCounter{}, store, newGuard(t, newMemEdgeStore()), roomy())
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Open(context.Background(), openReq(keyX, projectP)); got.Allow || got.Reason != domain.SSHDenyUnavailable {
		t.Fatalf("got %+v", got)
	}
	if store.sessionCount() != 0 {
		t.Fatal("a session was written with no budget counted")
	}
}

// No coalescing: identical opens are each decided and each get a row.
func TestOpen_IdenticalOpensAreEachDecidedAndEachGetASession(t *testing.T) {
	r := newRig(t, roomy())
	const opens = 1000
	ids := make(chan string, opens)
	var wg sync.WaitGroup
	for range opens {
		wg.Go(func() {
			got := r.open(keyX, projectP)
			if got.Allow {
				ids <- got.SessionID
			}
		})
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != opens || r.store.sessionCount() != opens || r.decider.calls() != opens {
		t.Fatalf("distinct ids %d, rows %d, decisions %d; want %d each", len(seen), r.store.sessionCount(), r.decider.calls(), opens)
	}
}

// A user with every in-flight slot taken is refused at once, and another
// user is not held behind them.
func TestOpen_AUserAtTheInFlightCapIsRefusedWhileAnotherOpens(t *testing.T) {
	cfg := roomy()
	cfg.PerUserInFlight, cfg.TotalInFlight = 1, 4
	r := newRig(t, cfg)
	hold := make(chan struct{})
	r.decider.hold = hold
	first := make(chan Opened, 1)
	go func() { first <- r.open(keyX, projectP) }()
	waitFor(t, func() bool { return r.decider.calls() == 1 })

	if got := r.open(keyX2, projectQ); got.Allow || got.Reason != domain.SSHDenyRateLimited {
		t.Fatalf("X's second call in flight: %+v", got)
	}
	r.decider.mu.Lock()
	r.decider.hold = nil
	r.decider.mu.Unlock()
	if got := r.open(keyY, projectP); !got.Allow {
		t.Fatalf("Y was held behind X: %+v", got)
	}
	close(hold)
	if got := <-first; !got.Allow {
		t.Fatalf("X's first open: %+v", got)
	}
	if got := r.open(keyX2, projectQ); !got.Allow {
		t.Fatalf("X's slot was not given back: %+v", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition never held")
		}
		time.Sleep(time.Millisecond)
	}
}

// A call naming no well-formed key or address is refused before any read, and
// nothing it named is stored.
func TestOpen_AMalformedKeyOrAddressIsRefusedUnread(t *testing.T) {
	r := newRig(t, roomy())
	for name, req := range map[string]service.SSHAuthorizeRequest{
		"key":     {KeyID: "key\nforged", Host: projectP, Port: domain.SSHPortPostgres, ClientIP: clientAddr},
		"address": {KeyID: keyX, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: "not-an-address"},
		"zone":    {KeyID: keyX, Host: projectP, Port: domain.SSHPortPostgres, ClientIP: "fe80::1%eth0"},
	} {
		if got := r.svc.Open(context.Background(), req); got.Allow || got.Reason != domain.SSHDenyForbidden {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if r.decider.calls() != 0 {
		t.Fatal("a malformed call reached the authorizer")
	}
	if err := r.svc.FlushRefusals(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, event := range r.store.eventList() {
		if event.KeyID != "" || event.ClientIP != "" {
			t.Fatalf("stored what a malformed call named: %+v", event)
		}
	}
}

// strictCounter refuses to refund on an ended context, as a networked counter does.
type strictCounter struct{ *ratelimit.Memory }

func (c strictCounter) Refund(ctx context.Context, key string, windowStart time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Memory.Refund(ctx, key, windowStart)
}

// cancellingStore is the bastion giving up while the session row is written.
type cancellingStore struct {
	*memStore
	cancel context.CancelFunc
}

func (s cancellingStore) OpenSession(ctx context.Context, _ Session) error {
	s.cancel()
	return ctx.Err()
}

// The bastion giving up mid-call still gives back every budget the open spent.
func TestOpen_ACallTheBastionGaveUpOnGivesItsBudgetBack(t *testing.T) {
	cfg := roomy()
	cfg.Limits.PerKey, cfg.Limits.PerUser, cfg.Limits.PerProject = 1, 1, 1
	d, counter := newDecider(), strictCounter{ratelimit.NewMemory()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc, err := NewService(d, d, counter, cancellingStore{memStore: newMemStore(), cancel: cancel}, newGuard(t, newMemEdgeStore()), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Open(ctx, openReq(keyX, projectP)); got.Allow {
		t.Fatalf("allowed with no session row: %+v", got)
	}
	after, err := NewService(d, d, counter, newMemStore(), newGuard(t, newMemEdgeStore()), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Open(context.Background(), openReq(keyX, projectP)); !got.Allow {
		t.Fatalf("the abandoned open kept its budget: %+v", got)
	}
}
