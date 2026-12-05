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

type blockingLookup struct{ deadlineSet chan bool }

func (b *blockingLookup) DatabaseKey(ctx context.Context, _ string) (string, bool, error) {
	_, has := ctx.Deadline()
	b.deadlineSet <- has
	<-ctx.Done()
	return "", false, ctx.Err()
}

func TestALookupRunsUnderADeadline(t *testing.T) {
	lookup := &blockingLookup{deadlineSet: make(chan bool, 1)}
	r := NewResolver(lookup, Options{LookupTimeout: 20 * time.Millisecond})
	if _, _, err := r.Resolve(context.Background(), "db-slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if !<-lookup.deadlineSet {
		t.Error("the lookup context had no deadline")
	}
}

func TestTheCacheIsBoundedAndEvictsMissesBeforeHits(t *testing.T) {
	keys := map[string]string{"db-hit1": "proj-1", "db-hit2": "proj-2"}
	lookup := newFakeLookup(keys)
	c := &clock{now: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	r := NewResolver(lookup, Options{Hit: time.Minute, Miss: 2 * time.Second, Now: c.Now, MaxEntries: 3})
	ctx := context.Background()
	for _, alias := range []string{"db-hit1", "db-miss1", "db-hit2", "db-miss2", "db-miss3", "db-miss4"} {
		if _, _, err := r.Resolve(ctx, alias); err != nil {
			t.Fatal(err)
		}
		if size := r.size(); size > 3 {
			t.Fatalf("after %s the cache holds %d entries, cap is 3", alias, size)
		}
	}
	for _, alias := range []string{"db-hit1", "db-hit2"} {
		before := lookup.calls[alias]
		r.Resolve(ctx, alias)
		if lookup.calls[alias] != before {
			t.Errorf("found id %s was evicted while misses were cached", alias)
		}
	}
}

func TestAFullCacheOfHitsStillAdmitsANewEntry(t *testing.T) {
	lookup := newFakeLookup(map[string]string{"db-a": "p1", "db-b": "p2", "db-c": "p3"})
	r := NewResolver(lookup, Options{Hit: time.Minute, MaxEntries: 2})
	for _, alias := range []string{"db-a", "db-b", "db-c"} {
		r.Resolve(context.Background(), alias)
	}
	if size := r.size(); size > 2 {
		t.Errorf("cache holds %d, cap is 2", size)
	}
}
