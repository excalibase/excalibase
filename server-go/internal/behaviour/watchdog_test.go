package behaviour

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type ledger struct {
	state RunState
	err   error
}

func (l ledger) LatestRunState(context.Context) (RunState, error) { return l.state, l.err }

type blindRecorder struct {
	calls []bool
	notes []string
}

func (b *blindRecorder) SetBlind(_ context.Context, blind bool, detail string) {
	b.calls = append(b.calls, blind)
	b.notes = append(b.notes, detail)
}

var watchNow = time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

func watch(l ledger, blind *blindRecorder) *Watchdog {
	return NewWatchdog(l, blind, 30*time.Minute, func() time.Time { return watchNow })
}

func TestWatchdog_RaisesTheAlertWhenTheLoopHasGoneSilent(t *testing.T) {
	last := watchNow.Add(-2 * time.Hour)
	blind := &blindRecorder{}

	watch(ledger{state: RunState{Latest: &Run{StartedAt: last, Outcome: RunOK}}}, blind).Check(context.Background())

	if len(blind.calls) != 1 || !blind.calls[0] {
		t.Fatalf("calls %v; a loop with no run for two hours must raise the alert", blind.calls)
	}
}

func TestWatchdog_RaisesTheAlertWhenTheLedgerCannotBeRead(t *testing.T) {
	blind := &blindRecorder{}

	watch(ledger{err: errors.New("db down")}, blind).Check(context.Background())

	if len(blind.calls) != 1 || !blind.calls[0] {
		t.Fatalf("calls %v; an unreadable ledger is blind", blind.calls)
	}
}

func TestWatchdog_NeverClearsTheAlert(t *testing.T) {
	blind := &blindRecorder{}
	recent := &Run{StartedAt: watchNow.Add(-time.Minute), Outcome: RunOK}

	watch(ledger{state: RunState{Latest: recent}}, blind).Check(context.Background())

	if len(blind.calls) != 0 {
		t.Fatalf("calls %v; a fresh good run must not resolve an alert the detector raised for an unwritable ledger", blind.calls)
	}
}

func TestWatchdog_ACanceledCheckRaisesNothing(t *testing.T) {
	blind := &blindRecorder{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	watch(ledger{err: context.Canceled}, blind).Check(ctx)

	if len(blind.calls) != 0 {
		t.Fatalf("calls %v; shutdown is not a blind ledger", blind.calls)
	}
}

func TestWatchdog_SaysNothingBeforeTheFirstRun(t *testing.T) {
	blind := &blindRecorder{}

	watch(ledger{}, blind).Check(context.Background())

	if len(blind.calls) != 0 {
		t.Fatalf("calls %v; starting is neither blind nor well", blind.calls)
	}
}

func TestWatchdog_ARunThatFailedStaysBlind(t *testing.T) {
	blind := &blindRecorder{}
	failed := &Run{StartedAt: watchNow.Add(-time.Minute), Outcome: RunFailed, Stage: StageHistory}

	watch(ledger{state: RunState{Latest: failed}}, blind).Check(context.Background())

	if len(blind.calls) != 1 || !blind.calls[0] {
		t.Fatalf("calls %v", blind.calls)
	}
}

type leadingNow struct{ lead bool }

func (l leadingNow) IsLeader(context.Context) (bool, error) { return l.lead, nil }

func TestWatchdog_ChecksOnTheTimerOnlyWhileLeading(t *testing.T) {
	last := watchNow.Add(-2 * time.Hour)
	blind := &blindRecorder{}
	w := watch(ledger{state: RunState{Latest: &Run{StartedAt: last, Outcome: RunOK}}}, blind)

	stop := w.Start(context.Background(), leadingNow{false}, 5*time.Millisecond)
	time.Sleep(40 * time.Millisecond)
	stop()
	if len(blind.calls) != 0 {
		t.Fatalf("a replica that does not lead raised %v", blind.calls)
	}
}

type syncBlind struct {
	mu    sync.Mutex
	calls []bool
}

func (b *syncBlind) SetBlind(_ context.Context, blind bool, _ string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, blind)
}

func (b *syncBlind) raised() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.calls) > 0 && b.calls[0]
}

func TestWatchdog_RaisesOnTheTimerWhileLeading(t *testing.T) {
	last := watchNow.Add(-2 * time.Hour)
	blind := &syncBlind{}
	w := NewWatchdog(ledger{state: RunState{Latest: &Run{StartedAt: last, Outcome: RunOK}}}, blind, 30*time.Minute, func() time.Time { return watchNow })

	stop := w.Start(context.Background(), leadingNow{true}, 5*time.Millisecond)
	defer stop()

	deadline := time.Now().Add(2 * time.Second)
	for !blind.raised() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !blind.raised() {
		t.Fatal("a leading replica never raised the alert on the timer")
	}
}
