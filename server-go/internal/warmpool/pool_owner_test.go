package warmpool

import (
	"context"
	"errors"
	"testing"
)

// The review's race (PR 1004, round 3): the pass listed the database while it
// was ACTIVE, then its owner paused it, which leaves it hibernated and fenced
// like any cold sleeper. The warm asks again under the disk's lease and leaves
// the paused database alone.
func TestWarmLeavesADatabaseItsOwnerPausedAfterThePassListedIt(t *testing.T) {
	steps := &fakeSteps{fenced: true, hibernated: true}
	w := newPoolWorld(t, steps)
	w.paused = true
	if err := w.pool.Warm(context.Background(), testDatabase()); !errors.Is(err, ErrNotPoolDatabase) {
		t.Fatalf("got %v", err)
	}
	if len(w.actions()) != 0 || !steps.hibernated {
		t.Fatalf("acted %v on a paused database", w.actions())
	}
}

// The status is read while the lease is held. A pause records PAUSING before
// it takes the lease, so either the warm reads PAUSING, or the pause meets the
// warm's lease and is retried after it.
func TestWarmAsksWhetherTheProjectIsActiveUnderTheLease(t *testing.T) {
	w := newPoolWorld(t, &fakeSteps{fenced: true, hibernated: true})
	if err := w.pool.Warm(context.Background(), testDatabase()); err != nil {
		t.Fatal(err)
	}
	if w.activeAsked == 0 || w.activeUnleased != 0 {
		t.Fatalf("asked %d times, %d without the lease", w.activeAsked, w.activeUnleased)
	}
}

func TestWarmStopsWhenTheProjectStatusCannotBeRead(t *testing.T) {
	w := newPoolWorld(t, &fakeSteps{fenced: true, hibernated: true})
	w.activeErr = errors.New("platform database down")
	if err := w.pool.Warm(context.Background(), testDatabase()); !errors.Is(err, w.activeErr) {
		t.Fatalf("got %v", err)
	}
	if len(w.actions()) != 0 {
		t.Fatalf("acted %v", w.actions())
	}
}
