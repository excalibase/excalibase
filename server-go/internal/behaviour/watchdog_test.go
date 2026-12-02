package behaviour

import (
	"context"
	"errors"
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

func TestWatchdog_ClearsTheAlertOnlyWhenARecentRunWasWell(t *testing.T) {
	blind := &blindRecorder{}
	recent := &Run{StartedAt: watchNow.Add(-time.Minute), Outcome: RunOK}

	watch(ledger{state: RunState{Latest: recent}}, blind).Check(context.Background())

	if len(blind.calls) != 1 || blind.calls[0] {
		t.Fatalf("calls %v; a healthy ledger clears the alert", blind.calls)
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
