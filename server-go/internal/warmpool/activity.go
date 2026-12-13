package warmpool

import (
	"strings"
	"sync"
	"time"
)

// An awake serverless database is judged idle by what its clients do, never by
// how many connections it has: the engine's pool keeps one open and pings it,
// and the CDC watcher streams all the time (EXC-995, design in
// docs/plans/EXC-994-warm-pods.md).

// Backend is one session on an app database, as pg_stat_activity shows it.
type Backend struct {
	Started time.Time
	// Changed is when its state last changed: a statement started or finished.
	Changed time.Time
	State   string
	// Work is a query that is more than housekeeping (a ping, SET, SHOW, ...).
	Work bool
	// Platform is the platform's own session: a non-client backend, or one of
	// postgres, streaming_replica or cdc_watcher.
	Platform bool
}

// ActivitySample is one reading of a database's app databases.
type ActivitySample struct {
	// At is the database's own clock when it was read.
	At time.Time
	// Sessions is pg_stat_database.sessions summed over the app databases.
	Sessions int64
	// Tuples is the rows read and written, summed over the app databases.
	Tuples int64
	// StatsReset is the latest stats reset, as a Unix time.
	StatsReset int64
	Backends   []Backend
}

// Active reports whether the database did client work between prev and cur. A
// first sample, or counters that went back, count as activity.
func Active(prev *ActivitySample, cur ActivitySample) bool {
	if prev == nil || cur.StatsReset != prev.StatsReset || cur.Sessions < prev.Sessions || cur.Tuples < prev.Tuples {
		return true
	}
	var started int64
	for _, b := range cur.Backends {
		if b.Started.After(prev.At) {
			started++
		}
		if !b.Platform && clientWorked(b, prev.At) {
			return true
		}
	}
	// A client that connected and left between the samples shows only in the
	// session count. A new session reads catalogs, so rows only count with none.
	return cur.Sessions-prev.Sessions > started || (started == 0 && cur.Tuples > prev.Tuples)
}

// clientWorked: an open transaction, a statement running now, or one that
// finished since the previous sample.
func clientWorked(b Backend, since time.Time) bool {
	if strings.HasPrefix(b.State, "idle in transaction") {
		return true
	}
	if !b.Work {
		return false
	}
	return b.State != "idle" || b.Changed.After(since)
}

// IdleTracker keeps each database's last sample and last activity. It lives on
// the leading replica; a new leader starts every count again, which only delays
// a sleep.
type IdleTracker struct {
	mu        sync.Mutex
	databases map[string]trackedActivity
}

type trackedActivity struct {
	last       *ActivitySample
	lastActive time.Time
}

// NewIdleTracker returns an empty tracker.
func NewIdleTracker() *IdleTracker {
	return &IdleTracker{databases: map[string]trackedActivity{}}
}

// Observe records a sample taken at now and returns how long the database has
// been idle.
func (t *IdleTracker) Observe(key string, sample ActivitySample, now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	tracked := t.databases[key]
	if Active(tracked.last, sample) {
		tracked.lastActive = now
	}
	tracked.last = &sample
	t.databases[key] = tracked
	return now.Sub(tracked.lastActive)
}

// Unreadable counts a sample that could not be read as activity.
func (t *IdleTracker) Unreadable(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.databases[key] = trackedActivity{lastActive: now}
}

// Retain forgets every database not in keep.
func (t *IdleTracker) Retain(keep map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for key := range t.databases {
		if !keep[key] {
			delete(t.databases, key)
		}
	}
}
