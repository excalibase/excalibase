package workqueue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSemaphoreBoundsAndReleases(t *testing.T) {
	s := NewSemaphore(1)
	ctx := context.Background()
	if err := s.Acquire(ctx); err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if s.InUse() != 1 {
		t.Errorf("InUse = %d, want 1", s.InUse())
	}
	full, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Acquire(full); err == nil {
		t.Error("a full semaphore must not hand out a slot to a cancelled caller")
	}
	s.Release()
	if s.InUse() != 0 {
		t.Errorf("InUse after release = %d, want 0", s.InUse())
	}
}

func TestSemaphoreZeroBecomesOne(t *testing.T) {
	if err := NewSemaphore(0).Acquire(context.Background()); err != nil {
		t.Fatalf("acquire: %v", err)
	}
}

func TestSemaphoreReleaseWithoutAcquirePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("Release without Acquire must panic")
		}
	}()
	NewSemaphore(1).Release()
}

func TestBackoffDelayDoublesAndCaps(t *testing.T) {
	cases := map[int]time.Duration{
		-1: 0, 0: 0, 1: time.Second, 2: 2 * time.Second, 5: 16 * time.Second,
		20: 300 * time.Second, 5000: 300 * time.Second,
	}
	for attempt, want := range cases {
		if got := BackoffDelay(attempt); got != want {
			t.Errorf("BackoffDelay(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestNewIDShapeMatchesTheRuntime(t *testing.T) {
	id, err := NewID()
	if err != nil {
		t.Fatalf("NewID: %v", err)
	}
	if len(id) != 30 {
		t.Errorf("length = %d, want 30", len(id))
	}
	for _, r := range id {
		if !strings.ContainsRune(idAlphabet, r) {
			t.Errorf("character %q is outside the alphabet", r)
		}
	}
}

// A guessable id is worse than none: no entropy means a refusal, never a
// value derived from the clock.
func TestNewIDRefusesWhenEntropyIsUnavailable(t *testing.T) {
	original := randRead
	randRead = func([]byte) (int, error) { return 0, errors.New("entropy source unavailable") }
	defer func() { randRead = original }()

	id, err := NewID()
	if err == nil || id != "" {
		t.Fatalf("NewID() = %q, %v; want empty and an error", id, err)
	}
}

func TestCronParserReadsFiveFieldsAndDescriptors(t *testing.T) {
	now := time.Date(2026, 1, 1, 10, 30, 0, 0, time.UTC)
	for _, expression := range []string{"0 * * * *", "@hourly"} {
		schedule, err := CronParser().Parse(expression)
		if err != nil {
			t.Fatalf("Parse(%q): %v", expression, err)
		}
		if want := now.Add(30 * time.Minute); !schedule.Next(now).Equal(want) {
			t.Errorf("%q next = %v, want %v", expression, schedule.Next(now), want)
		}
	}
}

func TestValidateCron(t *testing.T) {
	if err := ValidateCron(" */5 9-17 * * 1-5 "); err != nil {
		t.Errorf("valid expression refused: %v", err)
	}
	for _, bad := range []string{"", "@every 1m", "@yearly", "0 0 0 * * *", "61 * * * *"} {
		if err := ValidateCron(bad); !errors.Is(err, ErrInvalidSchedule) {
			t.Errorf("ValidateCron(%q) = %v, want ErrInvalidSchedule", bad, err)
		}
	}
}
