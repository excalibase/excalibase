package iam

import (
	"container/list"
	"fmt"
	"sync"
)

const defaultCacheEntries = 1024

type cacheKey struct {
	org     string
	id      string
	version int
}

// cacheEntry remembers the org it was stored for, so a lookup can confirm it.
type cacheEntry struct {
	org    string
	policy *Policy
}

// Cache keeps compiled policies by (org, id, version), least recently used out
// first once full. Policy ids are per org, so the org is part of the key: one
// org's form is never served to another. An edit makes a new version, so a
// stale form is never the one asked for. The loader runs only on a miss and the
// policy it returns is checked against the key.
type Cache struct {
	mutex   sync.Mutex
	limit   int
	order   *list.List
	entries map[cacheKey]*list.Element
}

// NewCache holds at most limit compiled policies; zero or less means the default.
func NewCache(limit int) *Cache {
	if limit < 1 {
		limit = defaultCacheEntries
	}
	return &Cache{limit: limit, order: list.New(), entries: map[cacheKey]*list.Element{}}
}

// Len is how many compiled policies are held.
func (c *Cache) Len() int {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	return len(c.entries)
}

// Get returns the compiled form of version `version` of policy `id` in org
// `orgID`, loading and compiling the document on a miss. denyBearing is the
// flag stored when the policy was created; a form whose DenyBearing differs is
// refused on a miss and on a hit alike, and a refused form is not kept.
// DenyBearing means "has a deny statement", not "still restricts something":
// a deny that matches nothing still counts. Managed policies are code, not
// rows, and are not served from here.
func (c *Cache) Get(orgID, id string, version int, denyBearing bool, load func() ([]byte, error)) (*Policy, error) {
	key := cacheKey{org: orgID, id: id, version: version}
	if !validSegment(orgID) || !validSegment(id) || version < 1 || IsManagedID(id) || load == nil {
		return nil, fmt.Errorf("policy %s version %d in org %s cannot be loaded", quote(id), version, quote(orgID))
	}
	policy := c.lookup(key)
	if policy == nil {
		var err error
		if policy, err = compileLoaded(key, load); err != nil {
			return nil, err
		}
		if policy.denyBearing != denyBearing {
			return nil, deniedFlagError(key)
		}
		return c.store(key, policy), nil
	}
	if policy.denyBearing != denyBearing {
		return nil, deniedFlagError(key)
	}
	return policy, nil
}

func deniedFlagError(key cacheKey) error {
	return fmt.Errorf("policy %s version %d: deny-bearing differs from the flag stored at creation", quote(key.id), key.version)
}

func compileLoaded(key cacheKey, load func() ([]byte, error)) (*Policy, error) {
	raw, err := load()
	if err != nil {
		return nil, fmt.Errorf("load policy %s version %d: %w", key.id, key.version, err)
	}
	doc, err := ParseDocument(raw)
	if err != nil {
		return nil, fmt.Errorf("policy %s version %d: %w", key.id, key.version, err)
	}
	return Compile(key.id, key.version, doc)
}

func (c *Cache) lookup(key cacheKey) *Policy {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	element, found := c.entries[key]
	if !found {
		return nil
	}
	entry := element.Value.(cacheEntry)
	if entry.org != key.org || entry.policy.id != key.id || entry.policy.version != key.version {
		c.order.Remove(element)
		delete(c.entries, key)
		return nil
	}
	c.order.MoveToFront(element)
	return entry.policy
}

// store keeps the first form stored for a key, so concurrent misses end up
// sharing one.
func (c *Cache) store(key cacheKey, policy *Policy) *Policy {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if element, found := c.entries[key]; found {
		return element.Value.(cacheEntry).policy
	}
	c.entries[key] = c.order.PushFront(cacheEntry{org: key.org, policy: policy})
	for len(c.entries) > c.limit {
		oldest := c.order.Back()
		stored := oldest.Value.(cacheEntry)
		delete(c.entries, cacheKey{org: stored.org, id: stored.policy.id, version: stored.policy.version})
		c.order.Remove(oldest)
	}
	return policy
}
