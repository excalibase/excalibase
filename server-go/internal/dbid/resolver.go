// Package dbid resolves either spelling of a database id to its internal key.
package dbid

import (
	"context"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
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

	MaxEntries    int           // cache bound; misses are evicted before found ids
	LookupTimeout time.Duration // deadline for one database lookup
}

const (
	defaultMaxEntries    = 10000
	defaultLookupTimeout = 2 * time.Second
)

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
	max     int
	timeout time.Duration
	mu      sync.Mutex
	entries map[string]entry
	// misses counts the remembered unknown ids, so a full cache with none is not walked for one.
	misses int
	// scanned counts the entries makeRoom looked at; tests read it.
	scanned int
}

// NewResolver builds a Resolver over lookup.
func NewResolver(lookup Lookup, options Options) *Resolver {
	resolver := &Resolver{lookup: lookup, hit: options.Hit, miss: options.Miss, now: options.Now, max: options.MaxEntries, timeout: options.LookupTimeout, entries: map[string]entry{}}
	if resolver.hit <= 0 {
		resolver.hit = 30 * time.Second
	}
	if resolver.miss <= 0 {
		resolver.miss = 2 * time.Second
	}
	if resolver.max <= 0 {
		resolver.max = defaultMaxEntries
	}
	if resolver.timeout <= 0 {
		resolver.timeout = defaultLookupTimeout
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
	read, err := storage.Within(ctx, r.timeout, func(ctx context.Context) (entry, error) {
		key, found, err := r.lookup.DatabaseKey(ctx, alias)
		return entry{key: key, found: found}, err
	})
	if err != nil {
		return "", false, err
	}
	key, found := read.key, read.found
	ttl := r.miss
	if found {
		ttl = r.hit
	}
	r.mu.Lock()
	r.makeRoom(alias)
	r.store(alias, entry{key: key, found: found, expires: now.Add(ttl)})
	r.mu.Unlock()
	return key, found, nil
}

// Held reports whether alias has an answer here that needs no new lookup to be trusted:
// a found id at any age (a refresh of it is not limited), or an unknown id not yet expired.
func (r *Resolver) Held(alias string) bool {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	cached, ok := r.entries[alias]
	return ok && (cached.found || now.Before(cached.expires))
}

// Alias is one public database id and the key it names.
type Alias struct {
	ID  string
	Key string
}

// Warm fills the cache with found ids from list before the first request, up to half
// the cache so unknown ids keep room. A failed list leaves the cache as it was.
func (r *Resolver) Warm(ctx context.Context, list func(ctx context.Context, limit int) ([]Alias, error)) error {
	limit := r.max / 2
	aliases, err := list(ctx, limit)
	if err != nil {
		return err
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, alias := range aliases {
		if i >= limit {
			break
		}
		r.makeRoom(alias.ID)
		r.store(alias.ID, entry{key: alias.Key, found: true, expires: now.Add(r.hit)})
	}
	return nil
}

func (r *Resolver) size() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}

// store keeps an entry and the count of misses in step.
// The caller holds the lock.
func (r *Resolver) store(alias string, e entry) {
	r.forget(alias)
	r.entries[alias] = e
	if !e.found {
		r.misses++
	}
}

// forget drops an entry, if any, and the count with it. The caller holds the lock.
func (r *Resolver) forget(alias string) {
	if old, present := r.entries[alias]; present {
		if !old.found {
			r.misses--
		}
		delete(r.entries, alias)
	}
}

// makeRoom frees one slot when the cache is full and alias is new: a remembered miss
// goes first, since an attacker can mint those at will, then any entry. With no miss
// held it takes the first entry it meets instead of searching for one.
// The caller holds the lock.
func (r *Resolver) makeRoom(alias string) {
	if _, present := r.entries[alias]; present || len(r.entries) < r.max {
		return
	}
	victim := ""
	for candidate, cached := range r.entries {
		r.scanned++
		victim = candidate
		if !cached.found || r.misses == 0 {
			break
		}
	}
	r.forget(victim)
}

// InvalidateKey forgets every alias of a database, and every remembered miss, so a
// database that was just created or deleted is seen as it is.
func (r *Resolver) InvalidateKey(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for alias, cached := range r.entries {
		if !cached.found || cached.key == key {
			r.forget(alias)
		}
	}
}
