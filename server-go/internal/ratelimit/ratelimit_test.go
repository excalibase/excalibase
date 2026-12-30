package ratelimit

import (
	"context"
	"errors"
	"strings"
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
	first, _ := counter.Take(ctx, "a", 1, time.Minute)
	if err := counter.Refund(ctx, "a", first.WindowStart); err != nil {
		t.Fatal(err)
	}
	if res, _ := counter.Take(ctx, "a", 1, time.Minute); !res.Allowed {
		t.Fatal("a refunded hit is spendable again")
	}
	if err := counter.Refund(ctx, "never-seen", time.Now()); err != nil {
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

func (c failingCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (failingCounter) Take(context.Context, string, int, time.Duration) (Result, error) {
	return Result{}, errDown
}
func (failingCounter) Refund(context.Context, string, time.Time) error { return errDown }
func (failingCounter) Clear(context.Context, ...string) error          { return errDown }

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

func TestMemoryCounterRefundIgnoresAHitFromAnEarlierWindow(t *testing.T) {
	clk := newClock()
	counter := NewMemoryWithClock(clk.Now)
	ctx := context.Background()
	old, _ := counter.Take(ctx, "k", 2, time.Minute)
	clk.Advance(time.Minute)
	counter.Take(ctx, "k", 2, time.Minute)
	if err := counter.Refund(ctx, "k", old.WindowStart); err != nil {
		t.Fatal(err)
	}
	counter.Take(ctx, "k", 2, time.Minute)
	if res, _ := counter.Take(ctx, "k", 2, time.Minute); res.Allowed {
		t.Fatal("a refund for the old window freed a hit in the new one")
	}
}

func TestLimiterTakeAndRefundGiveBackExactlyOneHit(t *testing.T) {
	limiter := NewLimiter(NewMemory(), "s", 1, time.Hour)
	ctx := context.Background()
	res, err := limiter.Take(ctx, "k")
	if err != nil || !res.Allowed {
		t.Fatalf("%+v %v", res, err)
	}
	if again, _ := limiter.Take(ctx, "k"); again.Allowed {
		t.Fatal("budget of one")
	}
	if err := limiter.Refund(ctx, "k", res); err != nil {
		t.Fatal(err)
	}
	if back, _ := limiter.Take(ctx, "k"); !back.Allowed {
		t.Fatal("a refunded hit is spendable again")
	}
}

// countingCounter counts how often the shared counter is reached.
type countingCounter struct {
	Counter
	takes atomic.Int64
}

func (c *countingCounter) Take(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	c.takes.Add(1)
	return c.Counter.Take(ctx, key, limit, window)
}

// A flood on one key reaches the shared counter about limit times per pod, not once per request.
func TestPrefilterStopsAFloodBeforeItReachesTheSharedCounter(t *testing.T) {
	shared := &countingCounter{Counter: NewMemory()}
	pod := NewPrefiltered(shared)
	ctx := context.Background()
	allowed := 0
	for i := 0; i < 1000; i++ {
		res, err := pod.Take(ctx, "k", 5, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		if res.Allowed {
			allowed++
		}
	}
	if allowed != 5 || shared.takes.Load() > 6 {
		t.Fatalf("allowed %d, shared counter reached %d times; want 5 allowed and about 5 calls", allowed, shared.takes.Load())
	}
}

func TestPrefilterStillSharesTheBudgetWithAnotherPod(t *testing.T) {
	shared := NewMemory()
	podA, podB := NewPrefiltered(shared), NewPrefiltered(shared)
	ctx := context.Background()
	allowed := 0
	for i := 0; i < 20; i++ {
		pod := podA
		if i%2 == 1 {
			pod = podB
		}
		if res, _ := pod.Take(ctx, "k", 5, time.Minute); res.Allowed {
			allowed++
		}
	}
	if allowed != 5 {
		t.Fatalf("allowed %d across two pods, want 5", allowed)
	}
}

func TestPrefilterLearnsThatTheSharedBudgetIsSpentByAnotherPod(t *testing.T) {
	shared := &countingCounter{Counter: NewMemory()}
	podA, podB := NewPrefiltered(shared), NewPrefiltered(shared)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		podA.Take(ctx, "k", 5, time.Minute)
	}
	podB.Take(ctx, "k", 5, time.Minute) // refused by the shared counter: B now knows
	before := shared.takes.Load()
	for i := 0; i < 100; i++ {
		podB.Take(ctx, "k", 5, time.Minute)
	}
	if shared.takes.Load() != before {
		t.Fatalf("a pod that learned the budget is spent still reached the shared counter %d times", shared.takes.Load()-before)
	}
}

func TestPrefilterReopensWhenTheWindowEnds(t *testing.T) {
	clk := newClock()
	shared := NewMemoryWithClock(clk.Now)
	pod := newPrefiltered(shared, clk.Now)
	ctx := context.Background()
	pod.Take(ctx, "k", 1, time.Minute)
	if res, _ := pod.Take(ctx, "k", 1, time.Minute); res.Allowed {
		t.Fatal("spent")
	}
	clk.Advance(time.Minute)
	if res, _ := pod.Take(ctx, "k", 1, time.Minute); !res.Allowed {
		t.Fatal("the window ended")
	}
}

func TestPrefilterClearAndRefundReachThePodsOwnCount(t *testing.T) {
	pod := NewPrefiltered(NewMemory())
	ctx := context.Background()
	first, _ := pod.Take(ctx, "k", 1, time.Hour)
	if err := pod.Refund(ctx, "k", first.WindowStart); err != nil {
		t.Fatal(err)
	}
	second, _ := pod.Take(ctx, "k", 1, time.Hour)
	if !second.Allowed {
		t.Fatal("a refunded hit is spendable again")
	}
	if err := pod.Clear(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	if res, _ := pod.Take(ctx, "k", 1, time.Hour); !res.Allowed {
		t.Fatal("a cleared key starts over")
	}
}

// A counter that cannot answer must not leave the pod believing it spent a hit.
func TestPrefilterDoesNotCountAHitTheSharedCounterFailed(t *testing.T) {
	flaky := &toggleCounter{Counter: NewMemory()}
	pod := NewPrefiltered(flaky)
	ctx := context.Background()
	flaky.down.Store(true)
	for i := 0; i < 10; i++ {
		if _, err := pod.Take(ctx, "k", 2, time.Minute); err == nil {
			t.Fatal("an unreadable counter must report")
		}
	}
	flaky.down.Store(false)
	if res, _ := pod.Take(ctx, "k", 2, time.Minute); !res.Allowed {
		t.Fatal("failed hits must not spend the pod's local budget")
	}
}

type toggleCounter struct {
	Counter
	down atomic.Bool
}

func (c *toggleCounter) Take(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	if c.down.Load() {
		return Result{}, errDown
	}
	return c.Counter.Take(ctx, key, limit, window)
}

// The pod's memory per key must not grow with the key: logins carry whatever name was typed.
func TestPrefilterKeepsOnlyAFixedSizeKeyPerEntry(t *testing.T) {
	pod := NewPrefiltered(NewMemory())
	pod.Take(context.Background(), strings.Repeat("n", 100_000), 5, time.Minute)
	pod.mu.Lock()
	defer pod.mu.Unlock()
	if len(pod.windows) != 1 {
		t.Fatalf("%d entries", len(pod.windows))
	}
	for key := range pod.windows {
		if len(key) > 64 {
			t.Fatalf("the pod keeps a %d-byte key; entries must not scale with what was typed", len(key))
		}
	}
}

// A refusal that names no window (the shared counter lost a race to a first insert) must not be remembered.
func TestPrefilterIgnoresARefusalThatNamesNoWindow(t *testing.T) {
	pod := NewPrefiltered(&noWindowRefusal{})
	pod.Take(context.Background(), "k", 5, time.Minute)
	pod.mu.Lock()
	defer pod.mu.Unlock()
	if len(pod.windows) != 0 {
		t.Fatalf("remembered a window with no start: %+v", pod.windows)
	}
}

type noWindowRefusal struct{ Counter }

func (c noWindowRefusal) Peek(ctx context.Context, key string, limit int, window time.Duration) (Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (noWindowRefusal) Take(context.Context, string, int, time.Duration) (Result, error) {
	return Result{Hits: 5}, nil
}

// A refund for a hit from an earlier window must leave the current window's local count alone.
func TestPrefilterRefundIgnoresAHitFromAnEarlierWindow(t *testing.T) {
	clk := newClock()
	shared := &countingCounter{Counter: NewMemoryWithClock(clk.Now)}
	pod := newPrefiltered(shared, clk.Now)
	ctx := context.Background()
	old, _ := pod.Take(ctx, "k", 2, time.Minute)
	clk.Advance(time.Minute)
	pod.Take(ctx, "k", 2, time.Minute)
	if err := pod.Refund(ctx, "k", old.WindowStart); err != nil {
		t.Fatal(err)
	}
	pod.Take(ctx, "k", 2, time.Minute)
	before := shared.takes.Load()
	if res, _ := pod.Take(ctx, "k", 2, time.Minute); res.Allowed {
		t.Fatal("the window's budget of two is spent")
	}
	if shared.takes.Load() != before {
		t.Fatal("the old window's refund lowered this window's local count, so the pod went back to the shared counter")
	}
}

func TestRetryAfterIsTheRestOfTheWindowInWholeSeconds(t *testing.T) {
	limiter := NewLimiter(NewMemory(), "s", 1, time.Minute)
	opened := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	cases := map[string]struct {
		window time.Time
		now    time.Time
		want   time.Duration
	}{
		"ten seconds in":                          {opened, opened.Add(10 * time.Second), 50 * time.Second},
		"part of a second rounds up":              {opened, opened.Add(10*time.Second + 400*time.Millisecond), 50 * time.Second},
		"the last instant is one":                 {opened, opened.Add(time.Minute - time.Millisecond), time.Second},
		"past the end is one":                     {opened, opened.Add(2 * time.Minute), time.Second},
		"no window named is one":                  {time.Time{}, opened, time.Second},
		"a clock behind never exceeds the window": {opened, opened.Add(-time.Hour), time.Minute},
	}
	for name, c := range cases {
		if got := limiter.RetryAfter(Result{WindowStart: c.window}, c.now); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestPeekCountsNothingAndSeesASpentBudget(t *testing.T) {
	for name, counter := range map[string]Counter{"memory": NewMemory(), "prefiltered": NewPrefiltered(NewMemory())} {
		t.Run(name, func(t *testing.T) { peekCountsNothing(t, NewLimiter(counter, "peek", 2, time.Minute)) })
	}
	if _, err := NewLimiter(NewPrefiltered(failingCounter{}), "peek", 1, time.Minute).Peek(context.Background(), "a"); err == nil {
		t.Fatal("a counter that cannot read must say so")
	}
}

func peekCountsNothing(t *testing.T, limit *Limiter) {
	ctx := context.Background()
	for range 5 {
		if res, err := limit.Peek(ctx, "a"); err != nil || !res.Allowed {
			t.Fatalf("unspent budget: %+v %v", res, err)
		}
	}
	for range 2 {
		if ok, _ := limit.Allow(ctx, "a"); !ok {
			t.Fatal("peeking spent the budget")
		}
	}
	for range 2 {
		res, err := limit.Peek(ctx, "a")
		if err != nil || res.Allowed || res.WindowStart.IsZero() {
			t.Fatalf("spent budget: %+v %v", res, err)
		}
	}
}
