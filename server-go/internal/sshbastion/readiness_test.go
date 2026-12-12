package sshbastion

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func newWatch(clock *lockedClock, nodes ...string) *sourceWatch {
	prefixes := make([]netip.Prefix, len(nodes))
	for i, node := range nodes {
		prefixes[i] = netip.MustParsePrefix(node)
	}
	return newSourceWatch(prefixes, 5*time.Minute, 20, clock.now)
}

func observeN(watch *sourceWatch, addr string, n int) {
	for range n {
		watch.observe(netip.MustParseAddr(addr))
	}
}

func TestOnlyNodeOrInternalAddressesFailReadiness(t *testing.T) {
	clock := newLockedClock()
	watch := newWatch(clock)
	observeN(watch, "10.42.0.1", 19)
	if err := watch.ready(); err != nil {
		t.Fatalf("19 samples are too few to judge: %v", err)
	}
	observeN(watch, "10.42.0.1", 1)
	if err := watch.ready(); err == nil {
		t.Fatal("20 connections all from an internal address passed readiness")
	}
	observeN(watch, "203.0.113.7", 1)
	if err := watch.ready(); err != nil {
		t.Fatalf("one real client address within the window: %v", err)
	}
}

func TestEveryInternalKindCountsAsNotAClient(t *testing.T) {
	for _, addr := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.9", "192.168.5.5", "100.64.1.1", "fd00::1", "fe80::1", "::1"} {
		clock := newLockedClock()
		watch := newWatch(clock)
		observeN(watch, addr, 20)
		if err := watch.ready(); err == nil {
			t.Errorf("20 connections from %s passed readiness", addr)
		}
	}
}

func TestAConfiguredNodeAddressCountsAsNotAClient(t *testing.T) {
	clock := newLockedClock()
	watch := newWatch(clock, "203.0.113.0/28")
	observeN(watch, "203.0.113.5", 20)
	if err := watch.ready(); err == nil {
		t.Fatal("20 connections from a node address passed readiness")
	}
	observeN(watch, "203.0.113.17", 1)
	if err := watch.ready(); err != nil {
		t.Fatalf("an address outside the node range is a client: %v", err)
	}
}

func TestOnlySamplesWithinTheWindowCount(t *testing.T) {
	clock := newLockedClock()
	watch := newWatch(clock)
	observeN(watch, "203.0.113.7", 1)
	clock.advance(5 * time.Minute)
	observeN(watch, "10.42.0.1", 20)
	if err := watch.ready(); err == nil {
		t.Fatal("a client seen 5 minutes ago kept the bastion ready")
	}
	clock.advance(5 * time.Minute)
	if err := watch.ready(); err != nil {
		t.Fatalf("samples older than the window still count: %v", err)
	}
}

// Served: connections from loopback alone turn the server unready and log one
// alert, not one per connection.
func TestTheServerTurnsUnreadyAndAlertsOnceWhenItSeesNoClientAddress(t *testing.T) {
	clock := newLockedClock()
	h := startBastionWith(t, allowAll(), withLimits(func(c *Config) {
		c.now = clock.now
		c.SourceWatchMinimum = 3
	}))
	if err := h.server.Ready(); err != nil {
		t.Fatalf("ready before any connection: %v", err)
	}
	for range 4 {
		failLogin(t, h, newEd25519Signer(t))
	}
	if !eventually(func() bool { return h.server.Ready() != nil }) {
		t.Fatal("loopback-only connections kept the server ready")
	}
	if got := strings.Count(h.logs.String(), msgNoClientAddress); got != 1 {
		t.Fatalf("alert logged %d times, want once", got)
	}
}

func TestHealthHandlerAnswersReadinessFromTheServer(t *testing.T) {
	clock := newLockedClock()
	s := newBareServer(t, func(c *Config) {
		c.now = clock.now
		c.SourceWatchMinimum = 1
	})
	handler := HealthHandler(s)
	if code := getCode(handler, "/readyz"); code != http.StatusOK {
		t.Fatalf("/readyz = %d before any connection", code)
	}
	s.watch.observe(netip.MustParseAddr("10.0.0.1"))
	if code := getCode(handler, "/readyz"); code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz = %d while only internal addresses are seen", code)
	}
	if code := getCode(handler, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz = %d, want 200 whatever readiness says", code)
	}
	if code := getCode(handler, "/other"); code != http.StatusNotFound {
		t.Fatalf("/other = %d", code)
	}
}

func getCode(handler http.Handler, path string) int {
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w.Code
}
