// Package ratelimit holds the counters behind the limits that protect accounts and
// mail from abuse. Production counts in Postgres so every replica spends one budget:
// per-process counters would hand each added replica its own copy of every limit.
package ratelimit

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Result is the outcome of one Take. Hits counts this one when it was allowed; a refused
// hit is not counted, so Hits then equals the limit. WindowStart names the window the hit
// belongs to: hand it back to Refund so a refund never lands in a later window.
type Result struct {
	Allowed     bool
	Hits        int
	WindowStart time.Time
}

// Counter counts hits per key in fixed windows that open at a key's first hit.
type Counter interface {
	// Take counts one hit unless the key already holds limit hits in its window. An error
	// means the count is unknown; callers guarding anything sensitive must refuse.
	Take(ctx context.Context, key string, limit int, window time.Duration) (Result, error)
	// Peek is Take without counting: Allowed says whether a hit would be.
	Peek(ctx context.Context, key string, limit int, window time.Duration) (Result, error)
	// Refund gives back one hit that never led to the work it paid for. It does nothing when
	// the key's window is no longer the one the hit was counted in (windowStart).
	Refund(ctx context.Context, key string, windowStart time.Time) error
	// Clear forgets the keys, as after a correct password.
	Clear(ctx context.Context, keys ...string) error
}

// Limiter is one named budget: limit hits per window for each key.
type Limiter struct {
	counter Counter
	scope   string
	limit   int
	window  time.Duration
}

// NewLimiter panics on a budget that allows nothing or forgets nothing: that is a wiring
// mistake, not a policy.
func NewLimiter(counter Counter, scope string, limit int, window time.Duration) *Limiter {
	if limit < 1 || window <= 0 {
		panic(fmt.Sprintf("ratelimit: %s limit %d and window %s must be positive", scope, limit, window))
	}
	return &Limiter{counter: counter, scope: scope, limit: limit, window: window}
}

// Allow spends one hit of the key's budget. It refuses, with the error, when the counter
// cannot say.
func (l *Limiter) Allow(ctx context.Context, key string) (bool, error) {
	res, err := l.Take(ctx, key)
	if err != nil {
		return false, err
	}
	return res.Allowed, nil
}

// Take is Allow that also returns the Result, for callers that may Refund the hit.
func (l *Limiter) Take(ctx context.Context, key string) (Result, error) {
	return storage.Within(ctx, takeTimeout, func(ctx context.Context) (Result, error) {
		return l.counter.Take(ctx, l.scope+"|"+key, l.limit, l.window)
	})
}

// Peek is Take without spending the hit.
func (l *Limiter) Peek(ctx context.Context, key string) (Result, error) {
	return storage.Within(ctx, takeTimeout, func(ctx context.Context) (Result, error) {
		return l.counter.Peek(ctx, l.scope+"|"+key, l.limit, l.window)
	})
}

// takeTimeout bounds the count a request waits on.
const takeTimeout = 5 * time.Second

// RetryAfter is how long a refused caller waits for its window to end: whole seconds, at least one
// and at most the window. A refusal that names no window (WindowStart zero, a hit that raced the
// window's creation) says one second, since the window's end is unknown.
func (l *Limiter) RetryAfter(refused Result, now time.Time) time.Duration {
	if refused.WindowStart.IsZero() {
		return time.Second
	}
	left := refused.WindowStart.Add(l.window).Sub(now)
	left = min(max(left, 0), l.window)
	return max(time.Second, (left+time.Second-1)/time.Second*time.Second)
}

// Refund gives back the hit a Take returned, if its window is still open.
func (l *Limiter) Refund(ctx context.Context, key string, taken Result) error {
	return l.counter.Refund(ctx, l.scope+"|"+key, taken.WindowStart)
}
