package sshbastion

import (
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/clientaddr"
)

const (
	// Each pending handshake holds a file descriptor for up to the handshake
	// timeout; the caps keep unauthenticated clients from exhausting them.
	defaultMaxPendingHandshakes          = 500
	defaultMaxPendingHandshakesPerSource = 5
	ipv6NetworkPrefixBits                = 48
	ipv4NetworkPrefixBits                = 24
	networkShareOfTotal                  = 4
	dropLogInterval                      = 10 * time.Second
	dropLogMessage                       = "connections dropped before the handshake by a rate or connection cap"
	// A network key never equals a host key, so one address is not counted twice against one key.
	networkKeyPrefix = "net:"
)

// source is where a connection comes from: the host one client usually owns
// (an IPv4 address or an IPv6 /64) and the network one customer usually owns
// (an IPv4 /24 or an IPv6 /48).
type source struct {
	host    string
	network string
}

// pendingLimiter counts handshakes in progress: in total, per host and per
// network, so neither one address nor one customer's address block can take
// every slot. An entry is removed when its count reaches zero, so the map
// holds at most two entries per pending handshake.
type pendingLimiter struct {
	mu         sync.Mutex
	total      int
	maxTotal   int
	maxHost    int
	maxNetwork int
	held       map[string]int
}

func newPendingLimiter(maxTotal, maxHost int) *pendingLimiter {
	return &pendingLimiter{maxTotal: maxTotal, maxHost: maxHost,
		maxNetwork: max(maxTotal/networkShareOfTotal, maxHost), held: map[string]int{}}
}

// acquire takes a slot for from and reports false when any cap is full.
func (l *pendingLimiter) acquire(from source) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.total >= l.maxTotal || l.held[from.host] >= l.maxHost || l.held[from.network] >= l.maxNetwork {
		return false
	}
	l.total++
	l.held[from.host]++
	l.held[from.network]++
	return true
}

// size is the number of handshakes in progress.
func (l *pendingLimiter) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total
}

// release gives back a slot taken by acquire.
func (l *pendingLimiter) release(from source) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	l.drop(from.host)
	l.drop(from.network)
}

func (l *pendingLimiter) drop(key string) {
	if l.held[key] <= 1 {
		delete(l.held, key)
		return
	}
	l.held[key]--
}

// sourceOf groups a client address into its host and network.
func sourceOf(addr net.Addr) source {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		ip := clientIP(addr)
		return source{host: ip, network: networkKeyPrefix + ip}
	}
	ip := tcp.AddrPort().Addr().Unmap().WithZone("")
	if !ip.Is6() {
		return source{host: ip.String(), network: networkKeyPrefix + masked(ip, ipv4NetworkPrefixBits)}
	}
	return source{host: clientaddr.Network(ip.String()), network: networkKeyPrefix + masked(ip, ipv6NetworkPrefixBits)}
}

func masked(ip netip.Addr, bits int) string {
	return netip.PrefixFrom(ip, bits).Masked().String()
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
	d.write(now)
}

// flush reports drops still unlogged once the interval since the last line has
// passed, so the end of a burst is not held until the next drop.
func (d *dropReporter) flush(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.unlogged == 0 || now.Sub(d.lastLogged) < d.interval {
		return
	}
	d.write(now)
}

func (d *dropReporter) write(now time.Time) {
	d.logger.Warn(dropLogMessage, "dropped", d.unlogged)
	d.lastLogged = now
	d.unlogged = 0
}
