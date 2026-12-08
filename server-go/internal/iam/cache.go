package iam

import (
	"container/list"
	"fmt"
	"sync"
)

const defaultCacheEntries = 1024

type cacheKey struct {
	id      string
	version int
}

// Cache keeps compiled policies by (id, version), least recently used out
// first once full. An edit makes a new version, so a stale form is never the
// one asked for. The loader runs only on a miss and the policy it returns is
// checked against the key, so one policy's form is never served for another.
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

// Get returns the compiled form of version `version` of policy `id`, loading
// and compiling the document on a miss. A failure is returned and not kept.
// The managed policies are code, not rows, and are not served from here.
func (c *Cache) Get(id string, version int, load func() ([]byte, error)) (*Policy, error) {
	key := cacheKey{id: id, version: version}
	if !validSegment(id) || version < 1 || IsManagedID(id) || load == nil {
		return nil, fmt.Errorf("policy %s version %d cannot be loaded", quote(id), version)
	}
	if policy := c.lookup(key); policy != nil {
		return policy, nil
	}
	raw, err := load()
	if err != nil {
		return nil, fmt.Errorf("load policy %s version %d: %w", id, version, err)
	}
	doc, err := ParseDocument(raw)
	if err != nil {
		return nil, fmt.Errorf("policy %s version %d: %w", id, version, err)
	}
	policy, err := Compile(id, version, doc)
	if err != nil {
		return nil, err
	}
	return c.store(key, policy), nil
}

func (c *Cache) lookup(key cacheKey) *Policy {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	element, found := c.entries[key]
	if !found {
		return nil
	}
	policy := element.Value.(*Policy)
	if policy.id != key.id || policy.version != key.version {
		c.order.Remove(element)
		delete(c.entries, key)
		return nil
	}
	c.order.MoveToFront(element)
	return policy
}

// store keeps the first form stored for a key, so concurrent misses end up
// sharing one.
func (c *Cache) store(key cacheKey, policy *Policy) *Policy {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if element, found := c.entries[key]; found {
		return element.Value.(*Policy)
	}
	c.entries[key] = c.order.PushFront(policy)
	for len(c.entries) > c.limit {
		oldest := c.order.Back()
		stored := oldest.Value.(*Policy)
		delete(c.entries, cacheKey{id: stored.id, version: stored.version})
		c.order.Remove(oldest)
	}
	return policy
}
