package orgguard

import (
	"context"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// stamped is one read with when it was made and the generation it predates.
type stamped[T any] struct {
	value      T
	at         time.Time
	generation uint64
}

// readCache keeps the last read of each key, and lets the checks of a key that
// is not cached wait for one read instead of each making their own: a burst of
// public requests costs the platform database one query (EXC-916).
type readCache[T any] struct {
	mu      sync.Mutex
	entries map[string]stamped[T]
	flights singleflight.Group
}

func newReadCache[T any]() *readCache[T] {
	return &readCache[T]{entries: map[string]stamped[T]{}}
}

func (c *readCache[T]) get(key string) (stamped[T], bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry, ok
}

func (c *readCache[T]) put(key string, entry stamped[T]) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= maxCachedProjects {
		c.entries = map[string]stamped[T]{}
	}
	c.entries[key] = entry
}

// cachedRead answers key from the cache while it is younger than the guard's
// freshness, otherwise reads it. A failed read falls back to the cached answer
// while it is younger than fallbackAge. A fresh call trusts nothing cached, so
// it neither answers from the cache nor falls back to it.
func cachedRead[T any](ctx context.Context, g *Guard, cache *readCache[T], key string, fresh bool,
	fallbackAge time.Duration, read func(context.Context) (T, error)) (T, error) {
	cached, ok := cache.get(key)
	usable := func(age time.Duration) bool {
		return ok && !fresh && cached.generation == generation.Load() && g.now().Sub(cached.at) < age
	}
	if usable(g.freshFor()) {
		return cached.value, nil
	}
	entry, err := readShared(ctx, cache, key, fresh, g.now, g.freshFor(), read)
	if err != nil {
		if usable(fallbackAge) {
			return cached.value, nil
		}
		var zero T
		return zero, err
	}
	return entry.value, nil
}

// readShared makes one read of key for every caller waiting on it. The read
// outlives a caller whose request ends, bounded by the read's own timeout, so
// one departed client never fails the others; that caller stops waiting at once.
// A fresh read joins no other: one that began before a change answers from before it.
func readShared[T any](ctx context.Context, cache *readCache[T], key string, fresh bool,
	now func() time.Time, freshFor time.Duration, read func(context.Context) (T, error)) (stamped[T], error) {
	load := func(ctx context.Context) (stamped[T], error) {
		// Taken before the read: an Invalidate during it leaves this copy stale.
		gen := generation.Load()
		value, err := read(ctx)
		if err != nil {
			return stamped[T]{}, err
		}
		entry := stamped[T]{value: value, at: now(), generation: gen}
		cache.put(key, entry)
		return entry, nil
	}
	if fresh {
		return load(ctx)
	}
	// The generation in the key keeps a check after Invalidate out of a read begun before it.
	flight := key + "#" + strconv.FormatUint(generation.Load(), 10)
	results := cache.flights.DoChan(flight, func() (any, error) {
		// A read that ended between this caller's cache miss and now already answered it.
		if entry, ok := cache.get(key); ok && entry.generation == generation.Load() && now().Sub(entry.at) < freshFor {
			return entry, nil
		}
		return load(context.WithoutCancel(ctx))
	})
	select {
	case result := <-results:
		if result.Err != nil {
			return stamped[T]{}, result.Err
		}
		entry, _ := result.Val.(stamped[T])
		return entry, nil
	case <-ctx.Done():
		return stamped[T]{}, unavailable(ctx.Err())
	}
}
