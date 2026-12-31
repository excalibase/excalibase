// Package lookuplimit decides whether a request may look up an id this server does not
// hold yet. A caller spends from its own allowance and, on the public side, from one
// allowance shared by every caller; a lookup that finds its id gives what it spent back.
package lookuplimit

import (
	"sync"
	"sync/atomic"
	"time"
)

const (
	addressPerSecond = 10
	addressBurst     = 20
	maxAddresses     = 10000

	allPerSecond = 50
	allBurst     = 100

	peerPerSecond = 100
	peerBurst     = 200
	maxPeers      = 1000
)

// bucket holds up to burst tokens and earns perSecond of them each second.
type bucket struct {
	mu        sync.Mutex
	perSecond float64
	burst     float64
	tokens    float64
	last      time.Time
}

func newBucket(perSecond, burst float64, now time.Time) *bucket {
	return &bucket{perSecond: perSecond, burst: burst, tokens: burst, last: now}
}

// refill adds what the time since the last call earned; a clock that went back earns nothing.
// The caller holds the lock.
func (b *bucket) refill(now time.Time) {
	if !now.After(b.last) {
		return
	}
	b.tokens += now.Sub(b.last).Seconds() * b.perSecond
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
	b.last = now
}

// take spends one token if there is one.
func (b *bucket) take(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// give returns one token taken earlier, whenever it comes, never above burst.
func (b *bucket) give(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill(now)
	b.tokens++
	if b.tokens > b.burst {
		b.tokens = b.burst
	}
}

// Limits holds the allowances of one server.
type Limits struct {
	now      func() time.Time
	mu       sync.Mutex
	public   map[string]*bucket
	internal map[string]*bucket
	all      *bucket
}

// New builds the allowances, read against now (time.Now when nil).
func New(now func() time.Time) *Limits {
	if now == nil {
		now = time.Now
	}
	return &Limits{
		now:      now,
		public:   map[string]*bucket{},
		internal: map[string]*bucket{},
		all:      newBucket(allPerSecond, allBurst, now()),
	}
}

// caller finds or makes the allowance of one caller; a full map starts over.
func (l *Limits) caller(internal bool, address string, now time.Time) *bucket {
	l.mu.Lock()
	defer l.mu.Unlock()
	buckets, limit, perSecond, burst := l.public, maxAddresses, float64(addressPerSecond), float64(addressBurst)
	if internal {
		buckets, limit, perSecond, burst = l.internal, maxPeers, peerPerSecond, peerBurst
	}
	b, ok := buckets[address]
	if ok {
		return b
	}
	if len(buckets) >= limit {
		buckets = map[string]*bucket{}
		if internal {
			l.internal = buckets
		} else {
			l.public = buckets
		}
	}
	b = newBucket(perSecond, burst, now)
	buckets[address] = b
	return b
}

// Admit lets one lookup through for the caller at address, or refuses it. An internal
// caller spends only its own allowance; a public one spends its own and then the shared
// one, and a refusal by the shared one gives the caller's token back.
func (l *Limits) Admit(internal bool, address string) (*Ticket, bool) {
	now := l.now()
	own := l.caller(internal, address, now)
	if !own.take(now) {
		return nil, false
	}
	if internal {
		return &Ticket{now: l.now, buckets: []*bucket{own}}, true
	}
	if !l.all.take(now) {
		own.give(now)
		return nil, false
	}
	return &Ticket{now: l.now, buckets: []*bucket{own, l.all}}, true
}

// Ticket is one admitted lookup.
type Ticket struct {
	now     func() time.Time
	buckets []*bucket
	given   atomic.Bool
}

// Found gives back what the lookup spent, once, at the time of the answer. A nil
// ticket, or a second call, does nothing.
func (t *Ticket) Found() {
	if t == nil || !t.given.CompareAndSwap(false, true) {
		return
	}
	now := t.now()
	for _, b := range t.buckets {
		b.give(now)
	}
}
