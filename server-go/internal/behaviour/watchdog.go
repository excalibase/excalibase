package behaviour

import (
	"context"
	"fmt"
	"log"
	"time"
)

// RunStates reads the run ledger.
type RunStates interface {
	LatestRunState(ctx context.Context) (RunState, error)
}

// Leader says whether this replica leads.
type Leader interface {
	IsLeader(ctx context.Context) (bool, error)
}

// Watchdog raises the blind alert when the detection loop has stopped. The
// detector only sets the alert when it runs, so a loop that died, or one that no
// replica leads, would leave the admin page saying blind and nobody told. The
// watchdog reads the ledger on its own timer and says so (EXC-844).
type Watchdog struct {
	runs       RunStates
	blind      BlindAlert
	staleAfter time.Duration
	now        func() time.Time
}

func NewWatchdog(runs RunStates, blind BlindAlert, staleAfter time.Duration, now func() time.Time) *Watchdog {
	return &Watchdog{runs: runs, blind: blind, staleAfter: staleAfter, now: now}
}

// Check reads the ledger once. A ledger it cannot read is blind; no run yet says nothing. It only raises:
// a fresh good run does not prove the detector could write its ledger, so the detector clears its own alert.
func (w *Watchdog) Check(ctx context.Context) {
	state, err := w.runs.LatestRunState(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		log.Printf("ERROR: behaviour watchdog: read the run ledger: %v", err)
		w.blind.SetBlind(ctx, true, "behaviour detection's run ledger cannot be read")
		return
	}
	health := Assess(state, w.now(), w.staleAfter)
	if health.State == HealthBlind {
		w.blind.SetBlind(ctx, true, w.detail(health))
	}
}

func (w *Watchdog) detail(health Health) string {
	if health.Stage != "" {
		return "behaviour detection failed at " + health.Stage
	}
	return fmt.Sprintf("behaviour detection has not run since %s", health.LastRun.UTC().Format(time.RFC3339))
}

// Start checks every interval while this replica leads. Returns a function that stops it.
func (w *Watchdog) Start(ctx context.Context, leader Leader, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if leading, err := leader.IsLeader(ctx); err != nil {
					log.Printf("behaviour watchdog: leadership check: %v", err)
				} else if leading {
					w.Check(ctx)
				}
			}
		}
	}()
	return cancel
}
