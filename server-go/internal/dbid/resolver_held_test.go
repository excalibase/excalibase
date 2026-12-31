package dbid

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestHeldIsTrueForAFoundIDAfterItExpires(t *testing.T) {
	r, c := newTestResolver(newFakeLookup(map[string]string{"db-abc": "proj-abc"}))
	if r.Held("db-abc") {
		t.Fatal("an id never asked for is held")
	}
	_, _, _ = r.Resolve(context.Background(), "db-abc")
	c.now = c.now.Add(time.Hour)
	if !r.Held("db-abc") {
		t.Error("a found id whose entry ran out is not held")
	}
}

func TestHeldIsFalseForAnExpiredMiss(t *testing.T) {
	r, c := newTestResolver(newFakeLookup(map[string]string{}))
	_, _, _ = r.Resolve(context.Background(), "db-gone")
	if !r.Held("db-gone") {
		t.Error("an unknown id just looked up is not held")
	}
	c.now = c.now.Add(3 * time.Second)
	if r.Held("db-gone") {
		t.Error("an unknown id whose entry ran out is still held")
	}
}

func TestWarmHoldsEveryListedID(t *testing.T) {
	lookup := newFakeLookup(map[string]string{})
	c := &clock{now: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)}
	r := NewResolver(lookup, Options{Hit: time.Minute, Now: c.Now, MaxEntries: 10})
	asked := 0
	err := r.Warm(context.Background(), func(_ context.Context, limit int) ([]Alias, error) {
		asked = limit
		var aliases []Alias
		for i := 0; i < 8; i++ {
			aliases = append(aliases, Alias{ID: fmt.Sprintf("db-%d", i), Key: fmt.Sprintf("proj-%d", i)})
		}
		return aliases, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if asked != 5 {
		t.Errorf("asked for %d ids, want half the cache (5)", asked)
	}
	for i := 0; i < 5; i++ {
		alias := fmt.Sprintf("db-%d", i)
		if !r.Held(alias) {
			t.Errorf("%s is not held after the warm start", alias)
		}
		if key, found, err := r.Resolve(context.Background(), alias); err != nil || !found || key != fmt.Sprintf("proj-%d", i) {
			t.Errorf("Resolve(%s) = %q %v %v", alias, key, found, err)
		}
	}
	if len(lookup.calls) != 0 {
		t.Errorf("warm ids were looked up: %v", lookup.calls)
	}
	if r.size() > 5 {
		t.Errorf("the warm start kept %d entries, more than half the cache", r.size())
	}
}

func TestAFailedWarmStartsEmpty(t *testing.T) {
	lookup := newFakeLookup(map[string]string{"db-abc": "proj-abc"})
	r, _ := newTestResolver(lookup)
	err := r.Warm(context.Background(), func(context.Context, int) ([]Alias, error) {
		return nil, errors.New("deadline exceeded")
	})
	if err == nil {
		t.Fatal("a failed list was not reported")
	}
	if r.size() != 0 {
		t.Errorf("a failed warm start kept %d entries", r.size())
	}
	if key, found, err := r.Resolve(context.Background(), "db-abc"); err != nil || !found || key != "proj-abc" {
		t.Errorf("after a failed warm start Resolve = %q %v %v", key, found, err)
	}
}
