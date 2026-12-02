package dbid

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type fakeLookup struct {
	mu    sync.Mutex
	keys  map[string]string
	calls map[string]int
	err   error
}

func newFakeLookup(keys map[string]string) *fakeLookup {
	return &fakeLookup{keys: keys, calls: map[string]int{}}
}

func (f *fakeLookup) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[alias]++
	if f.err != nil {
		return "", false, f.err
	}
	key, found := f.keys[alias]
	return key, found, nil
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newTestResolver(lookup Lookup) (*Resolver, *clock) {
	c := &clock{now: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	return NewResolver(lookup, Options{Hit: time.Minute, Miss: 2 * time.Second, Now: c.Now}), c
}

func TestEitherSpellingResolvesToTheKey(t *testing.T) {
	r, _ := newTestResolver(newFakeLookup(map[string]string{"proj-abc": "proj-abc", "db-abc": "proj-abc"}))
	for _, alias := range []string{"proj-abc", "db-abc"} {
		key, found, err := r.Resolve(context.Background(), alias)
		if err != nil || !found || key != "proj-abc" {
			t.Errorf("Resolve(%q) = %q %v %v, want proj-abc", alias, key, found, err)
		}
	}
}

func TestAnUnknownIDIsNotFound(t *testing.T) {
	r, _ := newTestResolver(newFakeLookup(map[string]string{}))
	for _, alias := range []string{"db-nope", "proj-nope"} {
		if _, found, err := r.Resolve(context.Background(), alias); found || err != nil {
			t.Errorf("Resolve(%q) found=%v err=%v, want not found and no error", alias, found, err)
		}
	}
}

func TestAnAnswerIsCachedUntilItExpires(t *testing.T) {
	lookup := newFakeLookup(map[string]string{"db-abc": "proj-abc"})
	r, c := newTestResolver(lookup)
	for i := 0; i < 3; i++ {
		_, _, _ = r.Resolve(context.Background(), "db-abc")
	}
	if lookup.calls["db-abc"] != 1 {
		t.Fatalf("lookups = %d, want 1 while cached", lookup.calls["db-abc"])
	}
	c.now = c.now.Add(2 * time.Minute)
	_, _, _ = r.Resolve(context.Background(), "db-abc")
	if lookup.calls["db-abc"] != 2 {
		t.Errorf("lookups = %d, want 2 after the entry expired", lookup.calls["db-abc"])
	}
}

func TestAMissIsCachedBrieflySoANewDatabaseIsSeenSoon(t *testing.T) {
	lookup := newFakeLookup(map[string]string{})
	r, c := newTestResolver(lookup)
	_, _, _ = r.Resolve(context.Background(), "db-new")
	_, _, _ = r.Resolve(context.Background(), "db-new")
	if lookup.calls["db-new"] != 1 {
		t.Fatalf("lookups = %d, want 1 while the miss is cached", lookup.calls["db-new"])
	}
	lookup.keys["db-new"] = "db-new"
	c.now = c.now.Add(3 * time.Second)
	if _, found, _ := r.Resolve(context.Background(), "db-new"); !found {
		t.Error("a database created after a miss must resolve once the miss expired")
	}
}

func TestAliasCacheInvalidatedOnDatabaseDelete(t *testing.T) {
	lookup := newFakeLookup(map[string]string{"proj-abc": "proj-abc", "db-abc": "proj-abc"})
	r, _ := newTestResolver(lookup)
	_, _, _ = r.Resolve(context.Background(), "db-abc")
	_, _, _ = r.Resolve(context.Background(), "proj-abc")
	delete(lookup.keys, "db-abc")
	delete(lookup.keys, "proj-abc")
	r.InvalidateKey("proj-abc")
	for _, alias := range []string{"db-abc", "proj-abc"} {
		if _, found, _ := r.Resolve(context.Background(), alias); found {
			t.Errorf("%s still resolves after its database was deleted", alias)
		}
	}
}

func TestAFailedLookupIsAnErrorAndNeverCached(t *testing.T) {
	lookup := newFakeLookup(map[string]string{"db-abc": "proj-abc"})
	lookup.err = errors.New("platform db down")
	r, _ := newTestResolver(lookup)
	if _, found, err := r.Resolve(context.Background(), "db-abc"); err == nil || found {
		t.Fatalf("found=%v err=%v, want an error", found, err)
	}
	lookup.err = nil
	if key, found, err := r.Resolve(context.Background(), "db-abc"); err != nil || !found || key != "proj-abc" {
		t.Errorf("after recovery: %q %v %v", key, found, err)
	}
}
