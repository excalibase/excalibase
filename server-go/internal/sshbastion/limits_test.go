package sshbastion

import (
	"testing"
	"time"
)

// fakeClock is a settable now.
type fakeClock struct{ at time.Time }

func (c *fakeClock) now() time.Time           { return c.at }
func (c *fakeClock) advance(by time.Duration) { c.at = c.at.Add(by) }

func newFakeClock() *fakeClock { return &fakeClock{at: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)} }

// A source gets its burst at once, then the rate; another source is unaffected.
func TestAcceptRateIsABurstThenTheRatePerSource(t *testing.T) {
	clock := newFakeClock()
	rate := newAcceptRate(10, 20, clock.now)
	for i := range 20 {
		if !rate.allow("198.51.100.7") {
			t.Fatalf("accept %d inside the burst was refused", i+1)
		}
	}
	if rate.allow("198.51.100.7") {
		t.Fatal("an accept past the burst was allowed")
	}
	if !rate.allow("198.51.100.8") {
		t.Fatal("another source was refused")
	}
	clock.advance(100 * time.Millisecond)
	if !rate.allow("198.51.100.7") {
		t.Fatal("no token after a tenth of a second at 10/s")
	}
	if rate.allow("198.51.100.7") {
		t.Fatal("two tokens after a tenth of a second at 10/s")
	}
	clock.advance(time.Hour)
	for i := range 20 {
		if !rate.allow("198.51.100.7") {
			t.Fatalf("the burst did not refill: accept %d", i+1)
		}
	}
	if rate.allow("198.51.100.7") {
		t.Fatal("refill went past the burst")
	}
}

// A source whose bucket is full again is forgotten, so the table holds only
// sources that connected within the last burst's refill time.
func TestAcceptRateForgetsRefilledSources(t *testing.T) {
	clock := newFakeClock()
	rate := newAcceptRate(10, 20, clock.now)
	for i := range 50 {
		rate.allow("203.0.113." + string(rune('0'+i%10)) + string(rune('0'+i/10)))
	}
	clock.advance(3 * time.Second)
	rate.allow("192.0.2.1")
	got := rate.tracked()
	if got != 1 {
		t.Fatalf("tracked = %d after every other source refilled, want 1", got)
	}
}

// One acquire takes every slot or none: a refused acquire leaves no count behind.
func TestSlotsAcquireAllOrNothing(t *testing.T) {
	slots := newSlots()
	a, b := slotLimit{key: "a", max: 1}, slotLimit{key: "b", max: 2}
	if !slots.acquire(a, b) {
		t.Fatal("first acquire refused")
	}
	if slots.acquire(a, b) {
		t.Fatal("a full limit was passed")
	}
	if slots.count("b") != 1 {
		t.Fatalf("a refused acquire left b at %d", slots.count("b"))
	}
	if !slots.acquire(b) {
		t.Fatal("b alone has room")
	}
	slots.release(a, b)
	slots.release(b)
	if slots.count("a") != 0 || slots.count("b") != 0 || slots.size() != 0 {
		t.Fatalf("after release a=%d b=%d size=%d", slots.count("a"), slots.count("b"), slots.size())
	}
	if !slots.acquire(a) {
		t.Fatal("a released slot is not free")
	}
}

// Past the early-drop start a pending handshake is dropped with a probability
// that grows to one at the hard cap, as OpenSSH's MaxStartups does.
func TestEarlyDropProbabilityGrowsFromStartToCap(t *testing.T) {
	for _, tc := range []struct {
		pending, start, hardCap int
		draw                    float64
		drop                    bool
	}{
		{pending: 99, start: 100, hardCap: 500, draw: 0, drop: false},
		{pending: 100, start: 100, hardCap: 500, draw: 0, drop: false},
		{pending: 101, start: 100, hardCap: 500, draw: 0, drop: true},
		{pending: 300, start: 100, hardCap: 500, draw: 0.49, drop: true},
		{pending: 300, start: 100, hardCap: 500, draw: 0.51, drop: false},
		{pending: 499, start: 100, hardCap: 500, draw: 0.999, drop: false},
		{pending: 10, start: 500, hardCap: 8, draw: 0, drop: false},
		{pending: 12, start: 10, hardCap: 10, draw: 0, drop: false},
	} {
		got := earlyDrop(tc.pending, tc.start, tc.hardCap, tc.draw)
		if got != tc.drop {
			t.Errorf("%+v: drop = %v", tc, got)
		}
	}
}

// The defaults are the plan's (EXC-966 section 3.7).
func TestLimitDefaultsAreThePlans(t *testing.T) {
	s, err := New(Config{HostKey: newHostKey(t), Keys: newFakeKeys(), Authorizer: allowAll(), Dialer: &fakeDialer{}, Reports: &fakeSink{}, DenyList: &fakeDeny{}, Events: &fakeEvents{}, Rechecker: &fakeRecheck{}})
	if err != nil {
		t.Fatal(err)
	}
	got := s.limits
	want := limits{
		acceptPerSecond: 10, acceptBurst: 20,
		pendingTotal: 500, pendingPerSource: 5, pendingDropStart: 100,
		connections: 2000, connectionsPerSource: 20, connectionsPerKey: 10,
		channelsPerConnection: 16, channels: 128, channelsPerUser: 16, channelsPerProject: 64,
		keepaliveInterval: 30 * time.Second, keepaliveMaxMissed: 3, forwardIdle: 30 * time.Minute,
	}
	if got != want {
		t.Fatalf("limits = %+v\nwant     %+v", got, want)
	}
}
