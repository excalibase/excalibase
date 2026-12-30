package ratelimit

import (
	"context"
	"sync"
	"time"
)

// maxPrefilterKeys bounds the keys one pod remembers; past it new keys go straight to the
// shared counter, which stays correct, just not shielded.
const maxPrefilterKeys = 100_000

// prefilterPruneEvery is how often a pod drops the windows it remembers that have ended.
const prefilterPruneEvery = time.Minute

type knownWindow struct {
	start time.Time
	ends  time.Time
	hits  int
}

// Prefiltered puts a per-pod memory in front of a shared counter. Once this pod has seen a
// key's budget spent (by its own hits or by the shared counter's refusal) it refuses further
// hits in that window without reaching the shared counter, so a flood on one key costs the
// database about `limit` calls per pod, not one per request. A hit the pod lets through is
// still counted in the shared counter, so the budget stays shared; the pod never allows more
// than the shared counter would. The cost is that a Clear made on another pod does not reach
// this pod until the window ends. The window end is read against this pod's clock, so replicas
// are assumed to keep time within seconds, as they must for the leader lease anyway.
type Prefiltered struct {
	shared Counter
	now    func() time.Time

	mu        sync.Mutex
	windows   map[string]*knownWindow
	lastPrune time.Time
}

// NewPrefiltered shields shared with a per-pod memory.
func NewPrefiltered(shared Counter) *Prefiltered { return newPrefiltered(shared, time.Now) }

func newPrefiltered(shared Counter, now func() time.Time) *Prefiltered {
	return &Prefiltered{shared: shared, now: now, windows: map[string]*knownWindow{}}
}

// Take implements Counter.
func (p *Prefiltered) Take(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	// The pod remembers a fixed-size digest, never the key: a login's key carries whatever
	// name was typed, up to the request body limit.
	digest := storedKey(key)
	if res, spent := p.spent(digest, limit); spent {
		return res, nil
	}
	res, err := p.shared.Take(ctx, key, limit, window)
	if err != nil {
		return res, err
	}
	p.remember(digest, limit, window, res)
	return res, nil
}

// Peek implements Counter. A budget seen spent is remembered, as by Take.
func (p *Prefiltered) Peek(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	digest := storedKey(key)
	if res, spent := p.spent(digest, limit); spent {
		return res, nil
	}
	res, err := p.shared.Peek(ctx, key, limit, window)
	if err != nil {
		return res, err
	}
	if !res.Allowed {
		p.remember(digest, limit, window, res)
	}
	return res, nil
}

// spent says whether this pod already knows key's current window has no hits left.
func (p *Prefiltered) spent(key string, limit int) (Result, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.windows[key]
	if !ok || !p.now().Before(w.ends) || w.hits < limit {
		return Result{}, false
	}
	return Result{Hits: w.hits, WindowStart: w.start}, true
}

func (p *Prefiltered) remember(key string, limit int, window time.Duration, res Result) {
	if res.WindowStart.IsZero() {
		return // a refusal that names no window has nothing to remember
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	p.prune(now)
	w, ok := p.windows[key]
	if !ok || !w.start.Equal(res.WindowStart) {
		if !ok && len(p.windows) >= maxPrefilterKeys {
			return
		}
		w = &knownWindow{start: res.WindowStart, ends: res.WindowStart.Add(window)}
		p.windows[key] = w
	}
	if res.Allowed {
		w.hits++
		return
	}
	w.hits = limit
}

func (p *Prefiltered) prune(now time.Time) {
	if now.Sub(p.lastPrune) < prefilterPruneEvery {
		return
	}
	p.lastPrune = now
	for key, w := range p.windows {
		if !now.Before(w.ends) {
			delete(p.windows, key)
		}
	}
}

// Refund implements Counter.
func (p *Prefiltered) Refund(ctx context.Context, key string, windowStart time.Time) error {
	p.mu.Lock()
	if w, ok := p.windows[storedKey(key)]; ok && w.start.Equal(windowStart) && w.hits > 0 {
		w.hits--
	}
	p.mu.Unlock()
	return p.shared.Refund(ctx, key, windowStart)
}

// Clear implements Counter.
func (p *Prefiltered) Clear(ctx context.Context, keys ...string) error {
	p.mu.Lock()
	for _, key := range keys {
		delete(p.windows, storedKey(key))
	}
	p.mu.Unlock()
	return p.shared.Clear(ctx, keys...)
}

// Sweep is not the pod's job: the leader sweeps the shared counter.
