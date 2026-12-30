package auth

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

func TestGateSlotsAreAShareOfMemoryAndCPU(t *testing.T) {
	const gib = 1 << 30
	cases := []struct {
		name string
		mem  uint64
		cpus int
		want int
	}{
		{"1 GiB pod, 2 cpus: memory share allows 4, cpu share 1", 1 * gib, 2, 1},
		{"1 GiB pod, 8 cpus: memory is the cap", 1 * gib, 8, 4},
		{"4 GiB pod, 8 cpus: cpu share is the cap", 4 * gib, 8, 4},
		{"4 GiB pod, 32 cpus: memory share is the cap", 4 * gib, 32, 16},
		{"tiny pod still gets one slot", 64 << 20, 1, 1},
		{"unknown memory falls back to cpu share", 0, 4, 2},
	}
	for _, tc := range cases {
		if got := gateSlots(tc.mem, tc.cpus); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestGateNeverRunsMoreThanItsSlots(t *testing.T) {
	const slots = 3
	line := NewLine(slots, 100, time.Minute)
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = runIn(context.Background(), line, "203.0.113.1", func() {
				now := running.Add(1)
				for {
					old := peak.Load()
					if now <= old || peak.CompareAndSwap(old, now) {
						break
					}
				}
				time.Sleep(5 * time.Millisecond)
				running.Add(-1)
			})
		}()
	}
	wg.Wait()
	if peak.Load() > slots {
		t.Fatalf("peak concurrency %d exceeds %d slots", peak.Load(), slots)
	}
}

// A hash that panics must not keep its place for good.
func TestGateGivesThePlaceBackAfterAPanic(t *testing.T) {
	line := NewLine(1, 10, time.Minute)
	func() {
		defer func() { _ = recover() }()
		_ = runIn(context.Background(), line, "", func() { panic("hash") })
	}()
	release, ok := line.TryEnter()
	if !ok {
		t.Fatal("the place was lost")
	}
	release()
}

// The same bound covers hashing and verifying: a saturated gate refuses both.
func TestPasswordFunctionsRefuseWhenTheGateIsFull(t *testing.T) {
	hash, err := HashPassword(context.Background(), testutil.FixturePassword("gate-seed"))
	if err != nil {
		t.Fatalf("seed hash: %v", err)
	}
	restore := ConfigurePasswordGate(0, time.Millisecond)
	defer restore()

	if _, err := HashPassword(context.Background(), testutil.FixturePassword("gate-hash")); !errors.Is(err, ErrBusy) {
		t.Errorf("HashPassword: got %v, want ErrBusy", err)
	}
	if _, err := VerifyPassword(context.Background(), testutil.FixturePassword("gate-seed"), hash, "203.0.113.5"); !errors.Is(err, ErrBusy) {
		t.Errorf("VerifyPassword: got %v, want ErrBusy", err)
	}
}
