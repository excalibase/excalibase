package middleware

import (
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// KeyFunc derives a rate-limit bucket key from a request. Returning ""
// disables rate limiting for that request (e.g. unauthenticated route's
// per-user limiter has no user yet).
type KeyFunc func(r *http.Request) string

// PerIP keys by the client address clientaddr resolved (an IPv6 client by its /64):
// X-Forwarded-For is believed only from the configured trusted proxies, never from a client.
func PerIP(r *http.Request) string {
	return clientaddr.Network(clientaddr.FromRequest(r))
}

// PerUser keys by authenticated user ID. Returns "" if no user is in
// context — caller decides whether to allow (typically combined with
// PerIP fallback) or fail closed.
func PerUser(r *http.Request) string {
	return callerBucket(r)
}

// callerBucket names who a request is for limiting: "u:<id>" for a user, "sa:<id>" for a service account.
// A service account has no user, so it must never fall into the empty-user bucket anonymous callers share; one
// without an id (the store never makes one) is limited by its network instead.
func callerBucket(r *http.Request) string {
	if account, ok := auth.GetServiceAccountPrincipal(r.Context()); ok {
		if account.ID == "" {
			return "sa-unidentified:" + PerIP(r)
		}
		return "sa:" + account.ID
	}
	if u := auth.GetUser(r.Context()); u != nil {
		return "u:" + u.ID
	}
	return ""
}

// PerProjectAndUser combines projectId from URL with user ID. Used on the
// per-project data plane so a chatty user on one project doesn't choke a
// quiet user on another.
func PerProjectAndUser(r *http.Request) string {
	pid, caller := projectIDFromURL(r), callerBucket(r)
	if pid == "" && caller == "" {
		return ""
	}
	if caller == "" {
		caller = "u:"
	}
	return "p:" + pid + "/" + caller
}

// PerProject keys by the project alone, so every member shares its budget:
// for writes whose cost lands on the platform, not on one caller.
func PerProject(r *http.Request) string {
	if pid := projectIDFromURL(r); pid != "" {
		return "p:" + pid
	}
	return ""
}

// projectIDFromURL reads the project ID that TenantContext middleware
// already attached. Returns "" on routes where TenantContext didn't fire.
func projectIDFromURL(r *http.Request) string {
	if pid, ok := TenantIDFromContext(r.Context()); ok {
		return pid
	}
	return ""
}

// rateLimiter is a single token-bucket entry.
type rateLimiter struct {
	tokens     float64
	capacity   float64
	refillRate float64 // tokens per second
	last       time.Time
	mu         sync.Mutex
}

func (b *rateLimiter) take(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += elapsed * b.refillRate
	if b.tokens > b.capacity {
		b.tokens = b.capacity
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	return false
}

// RateLimit returns a middleware that allows `burst` requests per
// `window` per key. Keys are derived per request via keyFn. Empty key from
// keyFn → request is passed through (no limiter applies).
//
// In-memory and per process: with several replicas each keeps its own count, so
// use it only for cost limits. Limits that guard against abuse use SharedRateLimit.
//
// Buckets are GC'd lazily when their key hasn't been touched for >= 10×
// window — bounds memory under random-key scans (e.g. IP scans).
func RateLimit(keyFn KeyFunc, burst int, window time.Duration) func(http.Handler) http.Handler {
	return rateLimitWithClock(keyFn, burst, window, time.Now)
}

// rateLimitWithClock is RateLimit with the clock a test can move by hand.
func rateLimitWithClock(keyFn KeyFunc, burst int, window time.Duration, now func() time.Time) func(http.Handler) http.Handler {
	return rateLimitWith(keyFn, newKeyLimiter(burst, window, now))
}

func rateLimitWith(keyFn KeyFunc, limiter *KeyLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := keyFn(r)
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}
			if !limiter.Allow(key) {
				w.Header().Set(headerRetryAfter, "1")
				http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// KeyLimiter is the token bucket behind RateLimit, for callers that key on
// something only the handler knows (a normalised address, say).
type KeyLimiter struct {
	state *rateState
}

// NewKeyLimiter allows `burst` per `window` per key.
func NewKeyLimiter(burst int, window time.Duration) *KeyLimiter {
	return newKeyLimiter(burst, window, time.Now)
}

func newKeyLimiter(burst int, window time.Duration, now func() time.Time) *KeyLimiter {
	if burst < 1 {
		burst = 1
	}
	if window <= 0 {
		window = time.Minute
	}
	state := &rateState{
		buckets: make(map[string]*rateLimiter),
		burst:   burst,
		rate:    float64(burst) / window.Seconds(),
		gcAfter: window * 10,
		now:     now,
		done:    make(chan struct{}),
		stopped: make(chan struct{}),
	}
	go state.gcLoop(window * 5)
	return &KeyLimiter{state: state}
}

// stop ends the cleanup loop; the process-wide limiters never need it, tests do.
func (l *KeyLimiter) stop() {
	l.state.once.Do(func() { close(l.state.done) })
}

// Allow takes one token from key's bucket.
func (l *KeyLimiter) Allow(key string) bool {
	return l.state.bucketFor(key).take(l.state.now())
}

type rateState struct {
	mu      sync.Mutex
	buckets map[string]*rateLimiter
	burst   int
	rate    float64
	gcAfter time.Duration
	now     func() time.Time
	done    chan struct{} // closed by stop
	stopped chan struct{} // closed when gcLoop has returned
	once    sync.Once
}

func (s *rateState) bucketFor(key string) *rateLimiter {
	s.mu.Lock()
	defer s.mu.Unlock()
	if b, ok := s.buckets[key]; ok {
		return b
	}
	b := &rateLimiter{
		tokens:     float64(s.burst),
		capacity:   float64(s.burst),
		refillRate: s.rate,
		last:       s.now(),
	}
	s.buckets[key] = b
	return b
}

// gcLoop periodically evicts buckets that haven't been touched recently.
// Bounds memory under unbounded distinct-key traffic (IP scans, random
// project IDs). Runs forever; finalised at process exit.
func (s *rateState) gcLoop(interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	defer close(s.stopped)
	for {
		select {
		case <-s.done:
			return
		case <-tick.C:
		}
		now := s.now()
		s.mu.Lock()
		for k, b := range s.buckets {
			b.mu.Lock()
			stale := now.Sub(b.last) > s.gcAfter
			b.mu.Unlock()
			if stale {
				delete(s.buckets, k)
			}
		}
		s.mu.Unlock()
	}
}

const headerRetryAfter = "Retry-After"

// sharedLimitUnavailableRetryAfter is how long a caller is told to wait when the shared
// counter cannot be read, in seconds.
const sharedLimitUnavailableRetryAfter = "5"

// SharedRateLimit is RateLimit counted in a ratelimit.Limiter, so every replica spends one
// budget. It is for limits that guard against abuse: when the counter cannot be read the
// request is refused with 503, never let through. An empty key passes, as with RateLimit.
// The window is fixed from a key's first request rather than a refilling bucket.
func SharedRateLimit(keyFn KeyFunc, limiter *ratelimit.Limiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := keyFn(r)
			if key == "" {
				next.ServeHTTP(w, r)
				return
			}
			taken, err := limiter.Take(r.Context(), key)
			if err != nil {
				log.Printf("ERROR: rate limit counter unavailable, refusing: %v", err)
				overbreak.NothingRan(w)
				w.Header().Set(headerRetryAfter, sharedLimitUnavailableRetryAfter)
				http.Error(w, `{"error":"temporarily unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			if !taken.Allowed {
				w.Header().Set(headerRetryAfter, strconv.Itoa(int(limiter.RetryAfter(taken, time.Now())/time.Second)))
				http.Error(w, `{"error":"rate limit exceeded"}`, http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
