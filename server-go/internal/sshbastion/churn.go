package sshbastion

import (
	"sync"
	"time"
)

// Tunnel-borne password guessing reaches the database from the bastion's own
// address, so it is throttled by key: a key whose forwards keep closing within
// seconds of opening is suspended for a while. Only that key: its user, the
// user's other keys and every other key are untouched. The numbers are the
// plan's (EXC-966 section 3.7) and are config, since pool validation loops can
// look the same.
const (
	defaultChurnShortOpen  = 2 * time.Second
	defaultChurnLimit      = 60
	defaultChurnWindow     = 5 * time.Minute
	defaultChurnSuspension = 15 * time.Minute
	churnSweepEvery        = time.Second
)

type churnSettings struct {
	shortOpen  time.Duration
	limit      int
	window     time.Duration
	suspension time.Duration
}

// churnTracker counts each key's short forwards over a sliding window, per
// replica and in memory. A key holds at most limit+1 times before it is
// suspended and its count cleared, and keys quiet for a window are swept.
type churnTracker struct {
	mu        sync.Mutex
	settings  churnSettings
	now       func() time.Time
	shorts    map[string][]time.Time
	until     map[string]time.Time
	lastSweep time.Time
}

func newChurnTracker(settings churnSettings, now func() time.Time) *churnTracker {
	return &churnTracker{settings: settings, now: now, shorts: map[string][]time.Time{}, until: map[string]time.Time{}}
}

// record notes a forward of keyID that ran from opened to closed and reports
// whether this one suspended the key.
func (c *churnTracker) record(keyID string, opened, closed time.Time) bool {
	if closed.Sub(opened) >= c.settings.shortOpen {
		return false
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep(now)
	if now.Before(c.until[keyID]) {
		return false
	}
	recent := append(c.inWindow(c.shorts[keyID], now), now)
	if len(recent) <= c.settings.limit {
		c.shorts[keyID] = recent
		return false
	}
	delete(c.shorts, keyID)
	c.until[keyID] = now.Add(c.settings.suspension)
	return true
}

// suspended reports whether keyID is suspended now.
func (c *churnTracker) suspended(keyID string) bool {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Before(c.until[keyID])
}

func (c *churnTracker) inWindow(times []time.Time, now time.Time) []time.Time {
	cutoff := now.Add(-c.settings.window)
	kept := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			kept = append(kept, at)
		}
	}
	return kept
}

// sweep forgets keys with no short forward in the window and suspensions that
// ended, at most once a second.
func (c *churnTracker) sweep(now time.Time) {
	if now.Sub(c.lastSweep) < churnSweepEvery {
		return
	}
	c.lastSweep = now
	for keyID, times := range c.shorts {
		if kept := c.inWindow(times, now); len(kept) > 0 {
			c.shorts[keyID] = kept
			continue
		}
		delete(c.shorts, keyID)
	}
	for keyID, until := range c.until {
		if !now.Before(until) {
			delete(c.until, keyID)
		}
	}
}

func (c *churnTracker) tracked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.shorts)
}
