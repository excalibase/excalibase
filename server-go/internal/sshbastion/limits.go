package sshbastion

import (
	"math"
	"sync"
	"time"
)

// The limits of EXC-966 section 3.7. Every count is per replica and in
// memory; none needs the control plane, so a flood is refused before it costs
// a control-plane call.
const (
	defaultAcceptPerSecond = 10
	defaultAcceptBurst     = 20
	// An address block (an IPv4 /24, an IPv6 /48) gets this many hosts' worth
	// of the accept rate, so rotating through its addresses is bounded too.
	networkAcceptShare           = 8
	defaultPendingDropStart      = 100
	defaultMaxConnections        = 2000
	defaultConnectionsPerSource  = 20
	defaultConnectionsPerKey     = 10
	defaultChannelsPerConnection = 16
	// x/crypto buffers up to 2 MiB per channel before it is read, so the
	// channel caps derive from a 512 MiB pod.
	defaultMaxChannels        = 128
	defaultChannelsPerUser    = 16
	defaultChannelsPerProject = 64
	defaultKeepaliveInterval  = 30 * time.Second
	defaultKeepaliveMaxMissed = 3
	defaultForwardIdle        = 30 * time.Minute

	slotAllConnections = "conns"
	slotAllChannels    = "chans"
	slotSourcePrefix   = "src:"
	slotKeyPrefix      = "key:"
	slotUserPrefix     = "user:"
	slotProjectPrefix  = "proj:"
)

// limits are the resolved caps of one server.
type limits struct {
	acceptPerSecond       float64
	acceptBurst           int
	pendingTotal          int
	pendingPerSource      int
	pendingDropStart      int
	connections           int
	connectionsPerSource  int
	connectionsPerKey     int
	channelsPerConnection int
	channels              int
	channelsPerUser       int
	channelsPerProject    int
	keepaliveInterval     time.Duration
	keepaliveMaxMissed    int
	forwardIdle           time.Duration
}

func limitsFrom(cfg Config) limits {
	acceptPerSecond := cfg.AcceptPerSecond
	if acceptPerSecond <= 0 {
		acceptPerSecond = defaultAcceptPerSecond
	}
	return limits{
		acceptPerSecond:       acceptPerSecond,
		acceptBurst:           orDefault(cfg.AcceptBurst, defaultAcceptBurst),
		pendingTotal:          orDefault(cfg.MaxPendingHandshakes, defaultMaxPendingHandshakes),
		pendingPerSource:      orDefault(cfg.MaxPendingHandshakesPerSource, defaultMaxPendingHandshakesPerSource),
		pendingDropStart:      orDefault(cfg.PendingDropStart, defaultPendingDropStart),
		connections:           orDefault(cfg.MaxConnections, defaultMaxConnections),
		connectionsPerSource:  orDefault(cfg.MaxConnectionsPerSource, defaultConnectionsPerSource),
		connectionsPerKey:     orDefault(cfg.MaxConnectionsPerKey, defaultConnectionsPerKey),
		channelsPerConnection: orDefault(cfg.MaxChannelsPerConnection, defaultChannelsPerConnection),
		channels:              orDefault(cfg.MaxChannels, defaultMaxChannels),
		channelsPerUser:       orDefault(cfg.MaxChannelsPerUser, defaultChannelsPerUser),
		channelsPerProject:    orDefault(cfg.MaxChannelsPerProject, defaultChannelsPerProject),
		keepaliveInterval:     orDefault(cfg.KeepaliveInterval, defaultKeepaliveInterval),
		keepaliveMaxMissed:    orDefault(cfg.KeepaliveMaxMissed, defaultKeepaliveMaxMissed),
		forwardIdle:           orDefault(cfg.ForwardIdleTimeout, defaultForwardIdle),
	}
}

// slotLimit is one counted cap: at most max held under key.
type slotLimit struct {
	key string
	max int
}

// slots counts what is held under each key. An acquire takes a slot under
// every limit it names or none, and a key whose count reaches zero is removed,
// so the map holds only what is in use.
type slots struct {
	mu   sync.Mutex
	held map[string]int
}

func newSlots() *slots { return &slots{held: map[string]int{}} }

func (s *slots) acquire(limits ...slotLimit) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, limit := range limits {
		if s.held[limit.key] >= limit.max {
			return false
		}
	}
	for _, limit := range limits {
		s.held[limit.key]++
	}
	return true
}

func (s *slots) release(limits ...slotLimit) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, limit := range limits {
		if s.held[limit.key] <= 1 {
			delete(s.held, limit.key)
			continue
		}
		s.held[limit.key]--
	}
}

func (s *slots) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[key]
}

func (s *slots) size() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.held)
}

// acceptRate is a token bucket per source: a burst at once, then the rate.
type acceptRate struct {
	mu        sync.Mutex
	rate      float64
	burst     float64
	now       func() time.Time
	buckets   map[string]bucket
	lastSweep time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newAcceptRate(perSecond float64, burst int, now func() time.Time) *acceptRate {
	return &acceptRate{rate: perSecond, burst: float64(burst), now: now, buckets: map[string]bucket{}}
}

// allow spends one token of source's bucket, reporting false when it is empty.
// Buckets that have refilled are forgotten on the way, so the table holds only
// sources seen within one refill time.
func (r *acceptRate) allow(source string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.forgetRefilled(now)
	current, seen := r.buckets[source]
	if !seen {
		current = bucket{tokens: r.burst, at: now}
	}
	current.tokens = r.refill(current, now)
	current.at = now
	if current.tokens < 1 {
		r.buckets[source] = current
		return false
	}
	current.tokens--
	r.buckets[source] = current
	return true
}

func (r *acceptRate) refill(b bucket, now time.Time) float64 {
	return math.Min(r.burst, b.tokens+now.Sub(b.at).Seconds()*r.rate)
}

// forgetRefilled sweeps at most once per second, so a flood from many sources
// does not walk the table on every accept.
func (r *acceptRate) forgetRefilled(now time.Time) {
	if now.Sub(r.lastSweep) < time.Second {
		return
	}
	r.lastSweep = now
	for source, b := range r.buckets {
		if r.refill(b, now) >= r.burst {
			delete(r.buckets, source)
		}
	}
}

func (r *acceptRate) tracked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.buckets)
}

// earlyDrop reports whether a new handshake is dropped while pending are in
// progress: never up to start (the chance is not above zero there), then with a probability that grows linearly to
// one at hardCap, so a flood is shed before the hard cap turns everyone away.
func earlyDrop(pending, start, hardCap int, draw float64) bool {
	if start >= hardCap {
		return false
	}
	return draw < float64(pending-start)/float64(hardCap-start)
}
