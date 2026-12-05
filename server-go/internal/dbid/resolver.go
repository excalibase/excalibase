// Package dbid resolves either spelling of a database id to its internal key.
package dbid

import (
	"context"
	"sync"
	"time"
)

// Lookup answers from the database_aliases table.
type Lookup interface {
	DatabaseKey(ctx context.Context, alias string) (key string, found bool, err error)
}

// Options tune the cache; zero values take the defaults.
type Options struct {
	Hit  time.Duration // how long a found id is kept
	Miss time.Duration // how long an unknown id is kept, short so a new database is seen soon
	Now  func() time.Time
}

type entry struct {
	key     string
	found   bool
	expires time.Time
}

// Resolver caches Lookup answers. A failed lookup is never cached.
type Resolver struct {
	lookup  Lookup
	hit     time.Duration
	miss    time.Duration
	now     func() time.Time
	mu      sync.Mutex
	entries map[string]entry
}

// NewResolver builds a Resolver over lookup.
func NewResolver(lookup Lookup, options Options) *Resolver {
	resolver := &Resolver{lookup: lookup, hit: options.Hit, miss: options.Miss, now: options.Now, entries: map[string]entry{}}
	if resolver.hit <= 0 {
		resolver.hit = 30 * time.Second
	}
	if resolver.miss <= 0 {
		resolver.miss = 2 * time.Second
	}
	if resolver.now == nil {
		resolver.now = time.Now
	}
	return resolver
}

// Resolve returns the internal key of alias; found is false for an unknown id.
func (r *Resolver) Resolve(ctx context.Context, alias string) (string, bool, error) {
	now := r.now()
	r.mu.Lock()
	cached, ok := r.entries[alias]
	r.mu.Unlock()
	if ok && now.Before(cached.expires) {
		return cached.key, cached.found, nil
	}
	key, found, err := r.lookup.DatabaseKey(ctx, alias)
	if err != nil {
		return "", false, err
	}
	ttl := r.miss
	if found {
		ttl = r.hit
	}
	r.mu.Lock()
	r.entries[alias] = entry{key: key, found: found, expires: now.Add(ttl)}
	r.mu.Unlock()
	return key, found, nil
}

// InvalidateKey forgets every alias of a database, and every remembered miss, so a
// database that was just created or deleted is seen as it is.
func (r *Resolver) InvalidateKey(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for alias, cached := range r.entries {
		if !cached.found || cached.key == key {
			delete(r.entries, alias)
		}
	}
}
