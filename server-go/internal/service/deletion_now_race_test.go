package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// beforeTheClaim runs do once, just before the lease is given.
type beforeTheClaim struct {
	ProjectOperationClaimer
	do func()
}

func (c *beforeTheClaim) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if do := c.do; do != nil {
		c.do = nil
		do()
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

// Protection turned on after the delete was admitted and before it holds the project: nothing stops, nothing goes.
func TestProtectionTurnedOnDuringDeleteNowStopsNothing(t *testing.T) {
	h, stopper := newStoppingGrace(t)
	h.svc.SetOperationClaimer(&beforeTheClaim{ProjectOperationClaimer: newInProcessOperationClaimer(), do: func() {
		row, on := h.row(t), true
		row.DeletionProtection = &on
		if err := h.store.Update(row); err != nil {
			t.Fatal(err)
		}
	}})

	err := h.svc.DeleteNow(context.Background(), graceProject, DeprovisionOptions{})
	row := h.row(t)
	if !errors.Is(err, ErrDeletionProtected) || len(stopper.stops) != 0 || row == nil || row.Status != string(domain.StatusActive) {
		t.Fatalf("%v, stops %v, row %+v; want it refused and running", err, stopper.stops, row)
	}
}

// countingStopper counts the stops, and those made while the project does not read DELETING.
type countingStopper struct {
	recordingStopper
	deleting     func() bool
	duringFirst  func()
	stops, early atomic.Int32
}

func (c *countingStopper) StopProjectWorkloads(context.Context, string) error {
	if !c.deleting() {
		c.early.Add(1)
	}
	if c.stops.Add(1) == 1 {
		c.duringFirst()
	}
	return nil
}

// Clicks, a drop by staff and the sweep at the same moment, and once more in the middle of the stop, are one deletion
// with one stop.
func TestTwoDeleteNowAreOneDeletion(t *testing.T) {
	for range 20 {
		h := newGraceHarness(t)
		h.now = time.Now().Add(time.Hour)
		stopper := &countingStopper{deleting: func() bool {
			row := h.row(t)
			return row != nil && row.Status == string(domain.StatusDeleting)
		}}
		h.svc.SetProjectWorkloadStopper(stopper)
		ctx := context.Background()
		click := func() error { return h.svc.DeleteNow(ctx, graceProject, DeprovisionOptions{}) }
		staff := func() error {
			return h.svc.DeprovisionWithOptions(ctx, graceProject, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)})
		}
		stopper.duringFirst = func() {
			h.svc.RunDueDeletions(ctx)
			for _, second := range []error{click(), staff()} {
				if !errors.Is(second, ErrProjectOperationRunning) {
					t.Errorf("a second delete while the first stops: %v, want busy", second)
				}
			}
		}
		var clicks sync.WaitGroup
		for range 4 {
			clicks.Go(func() { _ = click() })
			clicks.Go(func() { _ = staff() })
			clicks.Go(func() { h.svc.RunDueDeletions(ctx) })
		}
		clicks.Wait()
		if h.row(t) != nil || stopper.stops.Load() != 1 || stopper.early.Load() != 0 {
			t.Fatalf("row %+v, %d stops, %d before the record; want it gone after one stop", h.row(t), stopper.stops.Load(), stopper.early.Load())
		}
	}
}
