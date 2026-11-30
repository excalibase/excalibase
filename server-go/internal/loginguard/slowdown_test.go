package loginguard

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

func newTestSlowdown() (*Slowdown, *clock) {
	c := &clock{at: time.Unix(1_700_000_000, 0)}
	return NewSlowdown(ratelimit.NewMemoryWithClock(c.now), 10, 100*time.Millisecond, 2*time.Second, 50, time.Minute), c
}

func begin(s *Slowdown, identity string, times int) (last time.Duration, ok bool) {
	for i := 0; i < times; i++ {
		last, ok, _ = s.Begin(bg, identity, true)
	}
	return last, ok
}

func TestSlowdown_NoDelayWithinTheFreeAttempts(t *testing.T) {
	s, _ := newTestSlowdown()
	if d, ok := begin(s, "alice", 11); d != 0 || !ok {
		t.Fatalf("delay = %s ok=%v inside the free attempts", d, ok)
	}
}

func TestSlowdown_GrowsPerAttemptThenCaps(t *testing.T) {
	s, _ := newTestSlowdown()
	if d, _ := begin(s, "alice", 14); d != 300*time.Millisecond {
		t.Fatalf("delay = %s, want 300ms three attempts past the free ones", d)
	}
	if d, _ := begin(s, "alice", 30); d != 2*time.Second {
		t.Fatalf("delay = %s, want the 2s cap", d)
	}
}

func TestSlowdown_RefusesPastTheHardCapUntilTheWindowPasses(t *testing.T) {
	s, c := newTestSlowdown()
	if _, ok := begin(s, "alice", 50); !ok {
		t.Fatal("refused under the cap")
	}
	if _, ok, _ := s.Begin(bg, "alice", true); ok {
		t.Fatal("allowed past the hard cap")
	}
	c.at = c.at.Add(2 * time.Minute)
	if _, ok, _ := s.Begin(bg, "alice", true); !ok {
		t.Fatal("still refused after the window")
	}
}

func TestSlowdown_SuccessClearsTheCount(t *testing.T) {
	s, _ := newTestSlowdown()
	begin(s, "bob", 40)
	if err := s.Succeeded(bg, "bob"); err != nil {
		t.Fatal(err)
	}
	if d, ok := begin(s, "bob", 12); d != 100*time.Millisecond || !ok {
		t.Fatalf("after a success the count restarts: delay %s ok=%v (want the 1st delayed attempt, 100ms)", d, ok)
	}
}

func TestSlowdown_RejectsNonsense(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("a hard cap at or below the free attempts must panic")
		}
	}()
	NewSlowdown(ratelimit.NewMemory(), 10, time.Second, time.Second, 10, time.Minute)
}

func TestSlowdown_IsPerAccount(t *testing.T) {
	s, _ := newTestSlowdown()
	begin(s, "alice", 50)
	if _, ok, _ := s.Begin(bg, "carol", true); !ok {
		t.Fatal("one account's flood refused another")
	}
}

// A flood of junk usernames must not touch a real account that is at its cap.
func TestSlowdown_JunkNamesNeverTouchARealAccount(t *testing.T) {
	s, _ := newTestSlowdown()
	begin(s, "carol", 50)
	for i := 0; i < 2000; i++ {
		s.Begin(bg, fmt.Sprintf("junk-%d", i), false)
	}
	if _, ok, _ := s.Begin(bg, "carol", true); ok {
		t.Fatal("the account was allowed again after a flood of unknown names")
	}
}

func TestSlowdown_AKnownAndAnUnknownNameCountSeparately(t *testing.T) {
	s, _ := newTestSlowdown()
	begin(s, "same", 50)
	if _, ok, _ := s.Begin(bg, "same", false); !ok {
		t.Fatal("an unknown name shares the real account's count")
	}
}

func TestSlowdown_RefundGivesBackAnUncheckedAttempt(t *testing.T) {
	s, _ := newTestSlowdown()
	begin(s, "alice", 11)
	s.Refund(bg, "alice", true)
	// 10 counted; the next is the 11th, still free.
	if d, ok := begin(s, "alice", 1); d != 0 || !ok {
		t.Fatalf("after a refund the 11th attempt is free: %s %v", d, ok)
	}
	if err := s.Refund(bg, "ghost", false); err != nil {
		t.Fatal(err)
	}
}

func TestASlowdownThatCannotCountRefuses(t *testing.T) {
	s := NewSlowdown(brokenCounter{}, 10, time.Second, time.Second, 50, time.Minute)
	delay, ok, err := s.Begin(bg, "alice", true)
	if ok || delay != 0 || !errors.Is(err, errCounterDown) {
		t.Fatalf("begin = %s, %v, %v; want refused with the counter's error", delay, ok, err)
	}
}
