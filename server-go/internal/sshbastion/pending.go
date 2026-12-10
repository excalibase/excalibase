package sshbastion

import (
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	// Each pending handshake holds a file descriptor for up to the handshake
	// timeout; the caps keep unauthenticated clients from exhausting them.
	defaultMaxPendingHandshakes          = 1024
	defaultMaxPendingHandshakesPerSource = 16
	ipv6SourcePrefixBits                 = 64
	dropLogInterval                      = 10 * time.Second
)

// pendingLimiter counts handshakes in progress, in total and per source.
// A source's entry is removed when its count reaches zero, so the map holds
// at most one entry per pending handshake.
type pendingLimiter struct {
	mu        sync.Mutex
	total     int
	maxTotal  int
	maxSource int
	bySource  map[string]int
}

func newPendingLimiter(maxTotal, maxSource int) *pendingLimiter {
	return &pendingLimiter{maxTotal: maxTotal, maxSource: maxSource, bySource: map[string]int{}}
}

// acquire takes a slot for source and reports false when either cap is full.
func (l *pendingLimiter) acquire(source string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.maxTotal || l.bySource[source] >= l.maxSource {
		return false
	}
	l.total++
	l.bySource[source]++
	return true
}

// release gives back a slot taken by acquire.
func (l *pendingLimiter) release(source string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	if l.bySource[source] <= 1 {
		delete(l.bySource, source)
		return
	}
	l.bySource[source]--
}

// sourceKey groups client addresses the way one client usually owns them: a
// single IPv4 address, or an IPv6 /64.
func sourceKey(addr net.Addr) string {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return clientIP(addr)
	}
	ip := tcp.AddrPort().Addr().Unmap()
	if !ip.Is6() {
		return ip.String()
	}
	return netip.PrefixFrom(ip.WithZone(""), ipv6SourcePrefixBits).Masked().String()
}

// dropReporter logs dropped connections at most once per interval, with the
// number dropped since the last line, so a flood cannot flood the logs.
type dropReporter struct {
	mu         sync.Mutex
	logger     *slog.Logger
	interval   time.Duration
	lastLogged time.Time
	unlogged   int64
}

func (d *dropReporter) record(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.unlogged++
	if !d.lastLogged.IsZero() && now.Sub(d.lastLogged) < d.interval {
		return
	}
	d.logger.Warn("pending handshake cap reached, connections dropped", "dropped", d.unlogged)
	d.lastLogged = now
	d.unlogged = 0
}
