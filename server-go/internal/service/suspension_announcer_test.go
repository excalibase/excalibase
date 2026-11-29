package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// scriptedBus fails its first failures publishes, then accepts.
type scriptedBus struct {
	mu       sync.Mutex
	failures int
	attempts int
	sent     []domain.PolicyChangeEvent
}

func (b *scriptedBus) PublishConfirmed(_ context.Context, evt domain.PolicyChangeEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.attempts++
	if b.attempts <= b.failures {
		return errors.New("nats bus not connected")
	}
	b.sent = append(b.sent, evt)
	return nil
}

func (b *scriptedBus) snapshot() (attempts int, sent []domain.PolicyChangeEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.attempts, append([]domain.PolicyChangeEvent(nil), b.sent...)
}

var quickRetries = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestSuspensionAnnouncer_PublishesASuspensionEventForTheProject(t *testing.T) {
	bus := &scriptedBus{}
	announcer := NewSuspensionAnnouncer(bus, quickRetries)
	t.Cleanup(announcer.Close)

	if err := announcer.AnnounceSuspensionChange(context.Background(), "proj-1"); err != nil {
		t.Fatalf("announce: %v", err)
	}
	_, sent := bus.snapshot()
	want := domain.PolicyChangeEvent{ProjectID: "proj-1", Kind: domain.SuspensionChangeKind, Op: domain.OpChangeUpdate}
	if len(sent) != 1 || sent[0] != want {
		t.Fatalf("sent %+v, want [%+v]", sent, want)
	}
}

func TestSuspensionAnnouncer_ReportsAFailureAndKeepsRetryingUntilTheBusTakesIt(t *testing.T) {
	bus := &scriptedBus{failures: 3}
	announcer := NewSuspensionAnnouncer(bus, quickRetries)
	t.Cleanup(announcer.Close)

	err := announcer.AnnounceSuspensionChange(context.Background(), "proj-1")
	if err == nil {
		t.Fatal("a first attempt that failed must be reported to the admin")
	}
	eventually(t, "the background retry to deliver", func() bool {
		_, sent := bus.snapshot()
		return len(sent) == 1
	})
}

func TestSuspensionAnnouncer_GivesUpAfterItsLastRetry(t *testing.T) {
	bus := &scriptedBus{failures: 1 << 20}
	announcer := NewSuspensionAnnouncer(bus, quickRetries)
	t.Cleanup(announcer.Close)

	if err := announcer.AnnounceSuspensionChange(context.Background(), "proj-1"); err == nil {
		t.Fatal("want an error")
	}
	eventually(t, "every retry to run", func() bool {
		attempts, _ := bus.snapshot()
		return attempts == 1+len(quickRetries)
	})
	time.Sleep(30 * time.Millisecond)
	if attempts, _ := bus.snapshot(); attempts != 1+len(quickRetries) {
		t.Fatalf("%d attempts, want exactly %d", attempts, 1+len(quickRetries))
	}
}

func TestSuspensionAnnouncer_OneRetryLoopPerProject(t *testing.T) {
	bus := &scriptedBus{failures: 1 << 20}
	announcer := NewSuspensionAnnouncer(bus, []time.Duration{50 * time.Millisecond})
	t.Cleanup(announcer.Close)

	for range 3 {
		_ = announcer.AnnounceSuspensionChange(context.Background(), "proj-1")
	}
	eventually(t, "the single retry to run", func() bool {
		attempts, _ := bus.snapshot()
		return attempts >= 4
	})
	time.Sleep(80 * time.Millisecond)
	if attempts, _ := bus.snapshot(); attempts != 4 {
		t.Fatalf("%d attempts for 3 announcements, want 3 direct and 1 retry", attempts)
	}
}

func TestSuspensionAnnouncer_CloseStopsTheRetries(t *testing.T) {
	bus := &scriptedBus{failures: 1 << 20}
	announcer := NewSuspensionAnnouncer(bus, []time.Duration{20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond})
	_ = announcer.AnnounceSuspensionChange(context.Background(), "proj-1")
	announcer.Close()
	settled, _ := bus.snapshot()
	time.Sleep(100 * time.Millisecond)
	if attempts, _ := bus.snapshot(); attempts > settled+1 {
		t.Fatalf("retries continued after Close: %d attempts, %d at Close", attempts, settled)
	}
}

func TestDefaultAnnounceRetriesBackOffAndCoverTenMinutes(t *testing.T) {
	delays := defaultAnnounceRetries()
	var total time.Duration
	for _, delay := range delays {
		total += delay
	}
	if delays[0] != time.Second || total < 10*time.Minute || total > 11*time.Minute {
		t.Fatalf("first %v, total %v", delays[0], total)
	}
	for _, delay := range delays {
		if delay > 30*time.Second {
			t.Fatalf("a wait of %v exceeds the 30s ceiling", delay)
		}
	}
}

// blockingBus fails the first publish, then holds every later one until its
// context ends, as a bus that stopped answering does.
type blockingBus struct {
	mu       sync.Mutex
	attempts int
	inFlight chan struct{}
}

func (b *blockingBus) PublishConfirmed(ctx context.Context, _ domain.PolicyChangeEvent) error {
	b.mu.Lock()
	b.attempts++
	first := b.attempts == 1
	b.mu.Unlock()
	if first {
		return errors.New("nats bus not connected")
	}
	close(b.inFlight)
	<-ctx.Done()
	return ctx.Err()
}

func TestCloseEndsASendThatIsStillInFlight(t *testing.T) {
	bus := &blockingBus{inFlight: make(chan struct{})}
	announcer := NewSuspensionAnnouncer(bus, quickRetries)
	if err := announcer.AnnounceSuspensionChange(context.Background(), "proj-1"); err == nil {
		t.Fatal("the first publish fails, so the announce reports it")
	}
	select {
	case <-bus.inFlight:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry never reached the bus")
	}
	closed := make(chan struct{})
	go func() { announcer.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited on a send that nothing cancels")
	}
}
