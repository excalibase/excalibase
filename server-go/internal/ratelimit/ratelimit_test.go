package ratelimit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newClock() *clock { return &clock{now: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)} }

func TestMemoryCounterRefusesPastTheLimitWithoutCountingTheRefusal(t *testing.T) {
	counter := NewMemory()
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		res, err := counter.Take(ctx, "k", 3, time.Minute)
		if err != nil || !res.Allowed || res.Hits != i {
			t.Fatalf("hit %d: %+v, %v", i, res, err)
		}
	}
	for i := 0; i < 5; i++ {
		if res, _ := counter.Take(ctx, "k", 3, time.Minute); res.Allowed || res.Hits != 3 {
			t.Fatalf("a refused hit must not count: %+v", res)
		}
	}
}

func TestMemoryCounterWindowOpensAtTheFirstHitAndReopensAfterIt(t *testing.T) {
	clk := newClock()
	counter := NewMemoryWithClock(clk.Now)
	ctx := context.Background()
	counter.Take(ctx, "k", 1, time.Minute)
	clk.Advance(59 * time.Second)
	if res, _ := counter.Take(ctx, "k", 1, time.Minute); res.Allowed {
		t.Fatal("still inside the window")
	}
	clk.Advance(time.Second)
	if res, _ := counter.Take(ctx, "k", 1, time.Minute); !res.Allowed || res.Hits != 1 {
		t.Fatalf("a new window starts at 1: %+v", res)
	}
}

func TestMemoryCounterKeysAreIndependent(t *testing.T) {
	counter := NewMemory()
	ctx := context.Background()
	counter.Take(ctx, "a", 1, time.Minute)
	if res, _ := counter.Take(ctx, "b", 1, time.Minute); !res.Allowed {
		t.Fatal("another key has its own budget")
	}
}

func TestMemoryCounterRefundAndClear(t *testing.T) {
	counter := NewMemory()
	ctx := context.Background()
	counter.Take(ctx, "a", 1, time.Minute)
	if err := counter.Refund(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if res, _ := counter.Take(ctx, "a", 1, time.Minute); !res.Allowed {
		t.Fatal("a refunded hit is spendable again")
	}
	if err := counter.Refund(ctx, "never-seen"); err != nil {
		t.Fatal(err)
	}
	if err := counter.Clear(ctx, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if res, _ := counter.Take(ctx, "a", 1, time.Minute); !res.Allowed {
		t.Fatal("a cleared key starts over")
	}
}

func TestMemoryCounterSweepDropsOnlyExpiredWindows(t *testing.T) {
	clk := newClock()
	counter := NewMemoryWithClock(clk.Now)
	ctx := context.Background()
	counter.Take(ctx, "short", 1, time.Minute)
	counter.Take(ctx, "long", 1, time.Hour)
	clk.Advance(2 * time.Minute)
	removed, err := counter.Sweep(ctx)
	if err != nil || removed != 1 {
		t.Fatalf("removed %d, %v", removed, err)
	}
	if res, _ := counter.Take(ctx, "long", 1, time.Hour); res.Allowed {
		t.Fatal("a live window survives the sweep")
	}
}

func TestMemoryCounterConcurrentHitsNeverPassTheLimit(t *testing.T) {
	counter := NewMemory()
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, _ := counter.Take(context.Background(), "k", 7, time.Minute); res.Allowed {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 7 {
		t.Fatalf("allowed %d, want 7", allowed.Load())
	}
}

type failingCounter struct{}

var errDown = errors.New("db down")

func (failingCounter) Take(context.Context, string, int, time.Duration) (Result, error) {
	return Result{}, errDown
}
func (failingCounter) Refund(context.Context, string) error   { return errDown }
func (failingCounter) Clear(context.Context, ...string) error { return errDown }

func TestLimiterScopesKeysSoTwoLimitsDoNotShareABudget(t *testing.T) {
	counter := NewMemory()
	ctx := context.Background()
	first := NewLimiter(counter, "first", 1, time.Minute)
	second := NewLimiter(counter, "second", 1, time.Minute)
	if ok, _ := first.Allow(ctx, "k"); !ok {
		t.Fatal("first budget")
	}
	if ok, _ := second.Allow(ctx, "k"); !ok {
		t.Fatal("second budget is separate")
	}
	if ok, _ := first.Allow(ctx, "k"); ok {
		t.Fatal("first budget is spent")
	}
}

func TestLimiterFailsClosedWhenTheCounterErrors(t *testing.T) {
	limiter := NewLimiter(failingCounter{}, "scope", 5, time.Minute)
	ok, err := limiter.Allow(context.Background(), "k")
	if ok || !errors.Is(err, errDown) {
		t.Fatalf("a counter that cannot answer must refuse and say why: %v, %v", ok, err)
	}
}

func TestLimiterRejectsAnUnusableBudget(t *testing.T) {
	for _, tc := range []struct {
		limit  int
		window time.Duration
	}{{0, time.Minute}, {1, 0}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("limit %d window %s must panic", tc.limit, tc.window)
				}
			}()
			NewLimiter(NewMemory(), "s", tc.limit, tc.window)
		}()
	}
}
