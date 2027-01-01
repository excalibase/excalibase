package warmpool

import (
	"strings"
	"sync"
	"time"
)

// An awake serverless database is judged idle by what its clients do, never by
// how many connections it has: the engine's pool keeps one open and pings it,
// the CDC watcher streams all the time, and the scheduler and the metrics
// sampler connect and read on their own (EXC-995, design in
// docs/plans/EXC-994-warm-pods.md). Every count is by role, so the platform's
// own work is never a client's.

// Backend is one session on an app database, as pg_stat_activity shows it.
type Backend struct {
	Started time.Time
	// Changed is when its state last changed: a statement started or finished.
	Changed time.Time
	State   string
	// Work is a query that is more than housekeeping (a ping, SET, SHOW, ...).
	Work bool
	// Platform is the platform's own session: a non-client backend, or one of
	// postgres, streaming_replica, cnpg_metrics_exporter, cdc_watcher or
	// excalibase_scheduler.
	Platform bool
}

// ActivitySample is one reading of a database's app databases.
type ActivitySample struct {
	// At is the database's own clock when it was read.
	At time.Time
	// Calls is the statements pg_stat_statements counted for client roles in
	// the app databases, housekeeping left out. It is what shows a client that
	// connected, queried and left between two readings.
	Calls int64
	// StatsReset is when those counts were last reset, as a Unix time.
	StatsReset int64
	Backends   []Backend
}

// Active reports whether the database did client work between prev and cur. A
// first sample, or counters that went back, count as activity.
func Active(prev *ActivitySample, cur ActivitySample) bool {
	if prev == nil || cur.StatsReset != prev.StatsReset || cur.Calls < prev.Calls {
		return true
	}
	for _, b := range cur.Backends {
		if !b.Platform && clientWorked(b, prev.At) {
			return true
		}
	}
	return cur.Calls > prev.Calls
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
