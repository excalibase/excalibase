package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// busyPoolClaimer says the lock pool has no connection free for the first busy claims.
type busyPoolClaimer struct {
	ProjectOperationClaimer
	busy, calls int
}

func (c *busyPoolClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	c.calls++
	if c.calls <= c.busy {
		return nil, false, fmt.Errorf("%w: acquire conn", storage.ErrPoolBusy)
	}
	return c.ProjectOperationClaimer.Claim(ctx, projectID, op)
}

// Stopping a project takes every app's lease at once, beside the project's own:
// more than the lock pool holds must wait their turn, not fail the stop (EXC-916).
func TestAnAppStopWaitsForTheLockPool(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.claimer = &busyPoolClaimer{ProjectOperationClaimer: f.svc.claimer, busy: 2}
	if err := f.svc.StopProjectWorkloads(context.Background(), f.app.ProjectID); err != nil {
		t.Fatalf("the stop failed on a busy lock pool: %v", err)
	}
	if f.status() != apphost.StatusStopped {
		t.Fatalf("status = %s, want STOPPED", f.status())
	}
}

func TestAnAppLeaseGivesUpOnALockPoolThatStaysBusy(t *testing.T) {
	f := newLifecycleFixture(t, apphost.StatusRunning)
	f.svc.claimer = &busyPoolClaimer{ProjectOperationClaimer: f.svc.claimer, busy: 1 << 30}
	if _, err := f.svc.holdAppQueued(context.Background(), f.app.ProjectID, f.app.ID, OperationPause, deployLeaseRetry); !errors.Is(err, storage.ErrPoolBusy) {
		t.Fatalf("err = %v, want the busy pool", err)
	}
}
