package sshbastion

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	defaultSourceWatchWindow  = 5 * time.Minute
	defaultSourceWatchMinimum = 20
	// sourceWatchMixPercent is the share of connections from a node, proxy or
	// internal address that already means some path loses the client address.
	sourceWatchMixPercent = 5

	// msgNoClientAddress is the alert when every connection comes from a node,
	// proxy or internal address: per-address limits and bans would then key on
	// that one address and cut everyone behind it.
	msgNoClientAddress = "bastion sees no client address: every recent connection came from a node, proxy or internal address; the Service must keep the client address (externalTrafficPolicy: Local)"
)

// msgMixedClientAddress is the alert when a few connections come from a node,
// proxy or internal address among real clients: one entry address or server
// replaces the client address while the others keep it. Bans never name such an
// address, so the clients behind it escape them.
const msgMixedClientAddress = "bastion sees some connections from a node, proxy or internal address among client addresses: a path to this pod loses the client address and those clients cannot be banned"

// alarm is what a new connection changed in the watch: nothing, or the start of
// an episode of one kind.
type alarm int

const (
	alarmNone alarm = iota
	alarmMixed
	alarmNoClient
)

var errNoClientAddress = errors.New("no client address seen: the bastion would limit and ban by a node or proxy address")

// sourceWatch tells whether the bastion sees real client addresses. Counts are
// kept per minute over the window, so memory is bounded by its length.
type sourceWatch struct {
	mu      sync.Mutex
	nodes   []netip.Prefix
	window  time.Duration
	minimum int
	now     func() time.Time
	buckets map[time.Time]*watchBucket
	unready bool
	mixed   bool
}

type watchBucket struct{ clients, others int }

func newSourceWatch(nodes []netip.Prefix, window time.Duration, minimum int, now func() time.Time) *sourceWatch {
	return &sourceWatch{nodes: slices.Clone(nodes), window: window, minimum: minimum, now: now, buckets: map[time.Time]*watchBucket{}}
}

// isClient is an address a real client can connect from: not internal and
// not one of our nodes.
func (w *sourceWatch) isClient(addr netip.Addr) bool {
	addr = addr.Unmap()
	if domain.IsInternalSource(addr) {
		return false
	}
	return !slices.ContainsFunc(w.nodes, func(prefix netip.Prefix) bool { return prefix.Contains(addr) })
}

// observe counts one connection and reports the alarm it just started: unready
// (no client address at all) or mixed (a share of connections without one). Each
// is raised once per episode.
func (w *sourceWatch) observe(addr netip.Addr) alarm {
	minute := w.now().Truncate(time.Minute)
	client := w.isClient(addr)
	w.mu.Lock()
	defer w.mu.Unlock()
	bucket, ok := w.buckets[minute]
	if !ok {
		bucket = &watchBucket{}
		w.buckets[minute] = bucket
	}
	if client {
		bucket.clients++
	} else {
		bucket.others++
	}
	wasUnready, wasMixed := w.unready, w.mixed
	mixed, err := w.judge()
	w.unready, w.mixed = err != nil, mixed
	switch {
	case w.unready && !wasUnready:
		return alarmNoClient
	case w.mixed && !wasMixed:
		return alarmMixed
	}
	return alarmNone
}

// ready is nil unless the window holds at least minimum connections and not
// one from a client address. A mix alarms but does not fail readiness: the
// clients that keep their address are still served and still banned.
func (w *sourceWatch) ready() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	mixed, err := w.judge()
	w.unready, w.mixed = err != nil, mixed
	return err
}

// judge drops what left the window, then reports whether no connection came
// from a client address and whether a share of them did not.
func (w *sourceWatch) judge() (mixed bool, err error) {
	cutoff := w.now().Add(-w.window)
	clients, others := 0, 0
	for minute, bucket := range w.buckets {
		if !minute.After(cutoff) {
			delete(w.buckets, minute)
			continue
		}
		clients, others = clients+bucket.clients, others+bucket.others
	}
	if clients == 0 && others >= w.minimum {
		return false, errNoClientAddress
	}
	total := clients + others
	return total >= w.minimum && others*100 >= total*sourceWatchMixPercent, nil
}

// watchSource counts a new connection and returns the connection to serve.
// A client's address counts at once. A node or internal address counts only
// once it has sent something: kubelet's probes of the SSH port connect and
// hang up, and would otherwise raise the alert on any quiet bastion.
func (s *Server) watchSource(conn net.Conn) net.Conn {
	ip, ok := addrOf(conn.RemoteAddr())
	if !ok {
		return conn
	}
	if s.watch.isClient(ip) {
		s.countSource(ip)
		return conn
	}
	return &firstByteConn{Conn: conn, heard: func() { s.countSource(ip) }}
}

// countRefused counts a banned connection from a node or internal address: it
// is closed before it sends anything, and clients' own addresses were counted
// on arrival.
func (s *Server) countRefused(ip netip.Addr) {
	if !s.watch.isClient(ip) {
		s.countSource(ip)
	}
}

// countSource raises the alert when the bastion turns unready.
func (s *Server) countSource(ip netip.Addr) {
	switch s.watch.observe(ip) {
	case alarmNoClient:
		s.logger.Error(msgNoClientAddress)
	case alarmMixed:
		s.logger.Error(msgMixedClientAddress)
	}
}

// firstByteConn calls heard once, when the peer first sends data.
type firstByteConn struct {
	net.Conn
	once  sync.Once
	spoke atomic.Bool
	heard func()
}

// silent reports a peer that has sent nothing: a probe.
func (c *firstByteConn) silent() bool { return !c.spoke.Load() }

func (c *firstByteConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.spoke.Store(true)
		c.once.Do(c.heard)
	}
	return n, err
}

// addrOf is the client's address without its port or zone.
func addrOf(addr net.Addr) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(clientIP(addr))
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap().WithZone(""), true
}

// Ready is nil while the bastion can tell its clients apart. It fails when
// every recent connection came from a node, proxy or internal address: the
// client address is being lost before the pod, and per-address limits would
// fall on everyone at once.
func (s *Server) Ready() error { return s.watch.ready() }

// HealthHandler serves /healthz (the process is up) and /readyz (Ready).
func HealthHandler(s *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.Ready() != nil {
			http.Error(w, "not ready: no client address seen", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
