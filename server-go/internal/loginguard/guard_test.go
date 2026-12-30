package loginguard

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

type clock struct{ at time.Time }

func (c *clock) now() time.Time { return c.at }

var bg = context.Background()

func newTestGuard(limit int, window time.Duration) (*Guard, *clock) {
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	return New(ratelimit.NewMemoryWithClock(c.now), limit, window), c
}

func attempt(t *testing.T, g *Guard, identity string) bool {
	t.Helper()
	res, err := g.Attempt(bg, identity)
	if err != nil {
		t.Fatal(err)
	}
	return res.Allowed
}

func TestAttemptsBeyondTheLimitAreRefused(t *testing.T) {
	g, _ := newTestGuard(3, time.Minute)
	for i := 1; i <= 3; i++ {
		if !attempt(t, g, "alice@example.test") {
			t.Fatalf("attempt %d refused inside the budget", i)
		}
	}
	if attempt(t, g, "alice@example.test") {
		t.Fatal("fourth attempt allowed past a budget of three")
	}
}

func TestTheIdentityIsNormalised(t *testing.T) {
	g, _ := newTestGuard(1, time.Minute)
	attempt(t, g, "Alice@Example.test")
	if attempt(t, g, "  alice@example.TEST ") {
		t.Fatal("a case or whitespace variant escaped the budget")
	}
}

func TestIdentitiesHaveSeparateBudgets(t *testing.T) {
	g, _ := newTestGuard(1, time.Minute)
	attempt(t, g, "alice@example.test")
	if !attempt(t, g, "bob@example.test") {
		t.Fatal("one identity's failures locked out another")
	}
}

func TestTheBudgetReturnsAfterTheWindow(t *testing.T) {
	g, c := newTestGuard(1, time.Minute)
	attempt(t, g, "alice@example.test")
	c.at = c.at.Add(time.Minute)
	if !attempt(t, g, "alice@example.test") {
		t.Fatal("budget did not return once the window passed")
	}
}

func TestSuccessClearsTheCount(t *testing.T) {
	g, _ := newTestGuard(2, time.Minute)
	attempt(t, g, "alice@example.test")
	if err := g.Succeeded(bg, "alice@example.test"); err != nil {
		t.Fatal(err)
	}
	attempt(t, g, "alice@example.test")
	if !attempt(t, g, "alice@example.test") {
		t.Fatal("a success did not clear earlier failures")
	}
}

// Concurrent guesses for one identity cannot all slip in before any is counted.
func TestConcurrentAttemptsNeverExceedTheLimit(t *testing.T) {
	g, _ := newTestGuard(5, time.Minute)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res, _ := g.Attempt(bg, "alice@example.test"); res.Allowed {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != 5 {
		t.Fatalf("allowed %d concurrent attempts, want exactly 5", got)
	}
}

func TestNewRefusesAnEmptyBudgetOrNoCounter(t *testing.T) {
	for name, build := range map[string]func(){
		"zero limit": func() { New(ratelimit.NewMemory(), 0, time.Minute) },
		"no counter": func() { New(nil, 1, time.Minute) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s accepted", name)
				}
			}()
			build()
		}()
	}
}

// An attempt that was refused for load never had its password checked, so it
// must not spend the account's budget.
func TestRefundGivesBackAnAttemptThatWasNeverChecked(t *testing.T) {
	g, _ := newTestGuard(2, time.Hour)
	for i := 0; i < 5; i++ {
		taken, _ := g.Attempt(bg, "alice")
		if !taken.Allowed {
			t.Fatalf("attempt %d refused", i)
		}
		if err := g.Refund(bg, "alice", taken); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 2; i++ {
		if !attempt(t, g, "alice") {
			t.Fatalf("attempt %d refused inside the budget", i)
		}
	}
	if attempt(t, g, "alice") {
		t.Fatal("refunds must leave exactly the original budget")
	}
}

func TestRefundNeverGoesBelowZeroOrCreatesAnEntry(t *testing.T) {
	g, _ := newTestGuard(1, time.Hour)
	g.Refund(bg, "nobody", ratelimit.Result{WindowStart: time.Now()})
	g.Refund(bg, "nobody", ratelimit.Result{WindowStart: time.Now()})
	if !attempt(t, g, "nobody") || attempt(t, g, "nobody") {
		t.Fatal("an unmatched refund changed the budget")
	}
}

type brokenCounter struct{}

var errCounterDown = errors.New("counter down")

func (c brokenCounter) Peek(ctx context.Context, key string, limit int, window time.Duration) (ratelimit.Result, error) {
	return c.Take(ctx, key, limit, window)
}

func (brokenCounter) Take(context.Context, string, int, time.Duration) (ratelimit.Result, error) {
	// A result that looks allowed beside an error: the error must win.
	return ratelimit.Result{Allowed: true, Hits: 1}, errCounterDown
}
func (brokenCounter) Refund(context.Context, string, time.Time) error { return errCounterDown }
func (brokenCounter) Clear(context.Context, ...string) error          { return errCounterDown }

// A guard that cannot count must not let guesses through.
func TestAGuardThatCannotCountRefuses(t *testing.T) {
	g := New(brokenCounter{}, 5, time.Minute)
	res, err := g.Attempt(bg, "alice")
	if res.Allowed || !errors.Is(err, errCounterDown) {
		t.Fatalf("attempt = %v, %v; want refused with the counter's error", res.Allowed, err)
	}
	if err := g.Succeeded(bg, "alice"); !errors.Is(err, errCounterDown) {
		t.Fatalf("succeeded err = %v", err)
	}
	if err := g.Refund(bg, "alice", ratelimit.Result{}); !errors.Is(err, errCounterDown) {
		t.Fatalf("refund err = %v", err)
	}
}
