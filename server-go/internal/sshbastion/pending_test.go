package sshbastion

import (
	"bytes"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// dialFrom connects to the bastion from the loopback address source, so a
// test can play several client addresses. Linux routes all of 127/8 to lo.
func dialFrom(t *testing.T, addr, source string) net.Conn {
	t.Helper()
	dialer := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(source)}, Timeout: 5 * time.Second}
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		t.Skipf("cannot dial from %s on this host: %v", source, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// openPending opens count connections from source that never log in and
// returns how many of them the server served (sent its banner on).
func (h *harness) openPending(t *testing.T, source string, count int) int {
	t.Helper()
	served := 0
	for range count {
		if readBanner(t, dialFrom(t, h.addr, source)) {
			served++
		}
	}
	return served
}

func (h *harness) loginFrom(t *testing.T, source string, signer ssh.Signer) error {
	t.Helper()
	conn := dialFrom(t, h.addr, source)
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	sconn, chans, reqs, err := ssh.NewClientConn(conn, h.addr, h.clientConfig(ssh.PublicKeys(signer)))
	if err != nil {
		return err
	}
	client := ssh.NewClient(sconn, chans, reqs)
	t.Cleanup(func() { _ = client.Close() })
	return nil
}

func TestOneSourceCannotTakeEveryPendingHandshakeSlot(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 8, maxPendingHandshakesPerSource: 2})
	if served := h.openPending(t, "127.0.0.1", 8); served != 2 {
		t.Fatalf("one source got %d pending handshakes, want its cap of 2", served)
	}
	signer := newEd25519Signer(t)
	h.keys.register(t, signer.PublicKey(), keyIDA)
	if err := h.loginFrom(t, "127.0.1.2", signer); err != nil {
		t.Fatalf("a second source could not log in while the first held its slots: %v", err)
	}
}

func TestTheGlobalPendingHandshakeCapHoldsAcrossSources(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 2, maxPendingHandshakesPerSource: 2})
	// Each source sits in its own /24, so only the global cap can refuse the third.
	if h.openPending(t, "127.0.1.1", 1) != 1 || h.openPending(t, "127.0.2.1", 1) != 1 {
		t.Fatal("connections under both caps were not served")
	}
	if h.openPending(t, "127.0.3.1", 1) != 0 {
		t.Fatal("a third source was served past the global cap")
	}
}

func TestASourceGetsItsSlotBackWhenItsHandshakeEnds(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 8, maxPendingHandshakesPerSource: 1})
	first := dialFrom(t, h.addr, "127.0.0.1")
	if !readBanner(t, first) {
		t.Fatal("the first connection got no banner")
	}
	_ = first.Close()
	signer := newEd25519Signer(t)
	h.keys.register(t, signer.PublicKey(), keyIDA)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if h.loginFrom(t, "127.0.0.1", signer) == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the source's slot was not freed after its handshake ended")
}

func TestAFloodOfDroppedConnectionsLogsABoundedNumberOfLines(t *testing.T) {
	h := startBastionWith(t, allowAll(), bastionSetup{maxPendingHandshakes: 1, maxPendingHandshakesPerSource: 1})
	if h.openPending(t, "127.0.0.1", 1) != 1 {
		t.Fatal("the first connection was not served")
	}
	const flood = 100
	if served := h.openPending(t, "127.0.0.1", flood); served != 0 {
		t.Fatalf("%d connections over the cap were served", served)
	}
	if lines := strings.Count(h.logs.String(), dropLogMessage); lines == 0 || lines > 2 {
		t.Fatalf("%d drops wrote %d log lines, want 1 or 2", flood, lines)
	}
	if got := h.server.Stats().DroppedConnections; got != flood {
		t.Fatalf("DroppedConnections = %d, want %d", got, flood)
	}
}

func TestPendingLimiterForgetsASourceOnceItHasNoHandshakes(t *testing.T) {
	limiter := newPendingLimiter(3, 2)
	a, b, c := source{"a", "n1"}, source{"b", "n2"}, source{"c", "n3"}
	steps := []struct {
		source source
		want   bool
	}{{a, true}, {a, true}, {a, false}, {b, true}, {c, false}}
	for i, step := range steps {
		if got := limiter.acquire(step.source); got != step.want {
			t.Fatalf("step %d: acquire(%v) = %v, want %v (per-source cap 2, total cap 3)", i, step.source, got, step.want)
		}
	}
	limiter.release(a)
	if limiter.held["a"] != 1 || limiter.total != 2 {
		t.Fatalf("after one release: a=%d total=%d, want 1 and 2", limiter.held["a"], limiter.total)
	}
	limiter.release(a)
	limiter.release(b)
	if len(limiter.held) != 0 || limiter.total != 0 {
		t.Fatalf("entries left after every release: %v total=%d", limiter.held, limiter.total)
	}
}

// One customer usually holds a whole IPv6 /48 (or a run of IPv4 /24): spreading
// handshakes over its /64s must not fill the global cap.
func TestPendingLimiterCapsANetworkAcrossItsHosts(t *testing.T) {
	limiter := newPendingLimiter(16, 2) // network cap: a quarter of 16 = 4
	inNet := func(host string) source { return source{host, "2001:db8:1::/48"} }
	for i, host := range []string{"h1", "h1", "h2", "h2"} {
		if !limiter.acquire(inNet(host)) {
			t.Fatalf("acquire %d from the network refused below its cap", i)
		}
	}
	if limiter.acquire(inNet("h3")) {
		t.Fatal("a fresh host in a full network was admitted")
	}
	if !limiter.acquire(source{"other", "2001:db8:2::/48"}) {
		t.Fatal("a different network was refused while the global cap has room")
	}
	limiter.release(inNet("h2"))
	if limiter.acquire(inNet("h1")) {
		t.Fatal("a host past its own cap was admitted while its network had room")
	}
	if !limiter.acquire(inNet("h3")) {
		t.Fatal("the network stayed full after one of its handshakes ended")
	}
}

func TestSourceHostIsAnIPv6Slash64(t *testing.T) {
	cases := map[string]struct {
		addr net.Addr
		want string
	}{
		"ipv4":          {&net.TCPAddr{IP: net.ParseIP("198.51.100.7"), Port: 5}, "198.51.100.7"},
		"ipv4 in ipv6":  {&net.TCPAddr{IP: net.ParseIP("::ffff:198.51.100.7"), Port: 5}, "198.51.100.7"},
		"ipv6":          {&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:aaaa::1"), Port: 5}, "2001:db8:1:2::/64"},
		"ipv6 same /64": {&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:ffff::9"), Port: 5}, "2001:db8:1:2::/64"},
		"ipv6 zone":     {&net.TCPAddr{IP: net.ParseIP("fe80::1"), Zone: "eth0", Port: 5}, "fe80::/64"},
		"other network": {&net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: 5}, "203.0.113.9"},
	}
	for name, tc := range cases {
		if got := sourceOf(tc.addr).host; got != tc.want {
			t.Errorf("%s: host = %q, want %q", name, got, tc.want)
		}
	}
}

func TestSourceNetworkIsAnIPv6Slash48OrAnIPv4Slash24(t *testing.T) {
	cases := map[string]struct {
		addr net.Addr
		want string
	}{
		"ipv4":          {&net.TCPAddr{IP: net.ParseIP("198.51.100.7"), Port: 5}, "net:198.51.100.0/24"},
		"ipv4 in ipv6":  {&net.TCPAddr{IP: net.ParseIP("::ffff:198.51.100.7"), Port: 5}, "net:198.51.100.0/24"},
		"ipv6":          {&net.TCPAddr{IP: net.ParseIP("2001:db8:1:2:aaaa::1"), Port: 5}, "net:2001:db8:1::/48"},
		"other network": {&net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: 5}, "net:203.0.113.9"},
	}
	for name, tc := range cases {
		if got := sourceOf(tc.addr).network; got != tc.want {
			t.Errorf("%s: network = %q, want %q", name, got, tc.want)
		}
	}
}

func TestDropReporterLogsOncePerIntervalWithTheCount(t *testing.T) {
	var out bytes.Buffer
	reporter := &dropReporter{logger: slog.New(slog.NewTextHandler(&out, nil)), interval: time.Minute}
	start := time.Unix(1_000_000, 0)
	reporter.record(start)
	for i := range 5 {
		reporter.record(start.Add(time.Duration(i+1) * time.Second))
	}
	reporter.record(start.Add(time.Minute))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "dropped=1") || !strings.Contains(lines[1], "dropped=6") {
		t.Fatalf("counts not carried into the lines: %s", out.String())
	}
}

// A burst that ends inside the interval is still reported once the interval passes.
func TestDropReporterFlushReportsTheLastBurst(t *testing.T) {
	var out bytes.Buffer
	reporter := &dropReporter{logger: slog.New(slog.NewTextHandler(&out, nil)), interval: time.Minute}
	start := time.Unix(1_000_000, 0)
	reporter.record(start)
	for i := range 5 {
		reporter.record(start.Add(time.Duration(i+1) * time.Second))
	}
	reporter.flush(start.Add(30 * time.Second))
	if strings.Count(out.String(), dropLogMessage) != 1 {
		t.Fatalf("flush inside the interval wrote a line: %s", out.String())
	}
	reporter.flush(start.Add(time.Minute))
	reporter.flush(start.Add(2 * time.Minute))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], "dropped=5") {
		t.Fatalf("the last burst was not flushed exactly once: %s", out.String())
	}
}
