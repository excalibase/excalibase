package service

import (
	"context"
	"errors"
	"fmt"
)

// OpenJobClaimer is the one place where today's way meets the queue. Every click and every pass of today's way that changes a
// project takes its lease here, so a project with an open job is busy for all of them, also while that job waits for a machine
// or its turn and nobody holds the lease. A new operation gets that without writing it. Only a click of a kind that is on the
// queue does not come here: it saves its job, and the job's row decides (StartRouteTx).
type OpenJobClaimer struct {
	Inner ProjectOperationClaimer
	// Open says whether the project has an open job on the queue.
	Open func(ctx context.Context, projectID string) (bool, error)
	// RefusesDelete says whether the open job keeps a delete away too: staff hold it, or the database is being restored.
	RefusesDelete func(ctx context.Context, projectID string) (bool, error)
	// Older is asked before what removes or replaces a database: our own one may be older than the work done.
	Older RemovalGate
}

// OperationDeletionChange is another choice for the backups of a scheduled delete. It is not a delete: beside an open job it is
// busy, for the job would go on with what it was told before, and delete what the customer has just kept.
const OperationDeletionChange ProjectOperation = "deletion change"

// OperationDeletionBack is a scheduled delete taken back. It goes past an open job, also one staff hold: the state it writes is newer
// than the job's word, so the job does nothing more. From its step without return on the project is DELETING, and there is nothing
// to take back.
const OperationDeletionBack ProjectOperation = "deletion taken back"

// OperationRestoreEnd is the last write of a restore that has replaced its database: it removes nothing any more, and the gate was
// asked before the replace. Refused here, a database that serves again would stay closed to its customer.
const OperationRestoreEnd ProjectOperation = "end of a restore"

// replaces are the operations that go by our rows and remove or replace a customer's database, or promise that it stays. The retry of
// a failed project on a single host removes what the failed try left.
var replaces = map[ProjectOperation]bool{OperationDeletion: true, OperationDeletionChange: true, OperationDeletionBack: true, OperationRestore: true, OperationRollbackRetry: true, OperationMajorUpgrade: true, OperationRetryFailed: true}

// Claim takes the lease first and looks then, so a job saved in between is seen or waits for this lease. A delete is let
// through over any open job but one that RefusesDelete names: that job's row goes with the project's rows.
func (c *OpenJobClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if replaces[op] {
		// A delete taken back removes nothing: refused for a note that is only silent, the project would go when its day comes.
		if err := c.Older.mayRemove(ctx); err != nil && (op != OperationDeletionBack || !errors.Is(err, ErrOlderNotKnown)) {
			return nil, false, err
		}
	}
	release, claimed, err := c.Inner.Claim(ctx, projectID, op)
	if err != nil || !claimed || op == OperationDeletionBack {
		return release, claimed, err
	}
	busy := c.Open
	if op == OperationDeletion {
		busy = c.RefusesDelete
	}
	askCtx, done := context.WithTimeout(ctx, gateAnswers)
	defer done()
	open, err := busy(askCtx, projectID)
	if err != nil {
		release()
		return nil, false, fmt.Errorf("look for an open job of the project: %w", err)
	}
	if open {
		release()
		return nil, false, nil
	}
	return release, true, nil
}

// RefuseDeletion says no before a delete stops anything, for the reasons Claim has later; nil: go on.
func (c *OpenJobClaimer) RefuseDeletion(ctx context.Context, projectID string) error {
	if err := c.Older.mayRemove(ctx); err != nil {
		return err
	}
	askCtx, done := context.WithTimeout(ctx, gateAnswers)
	defer done()
	refuses, err := c.RefusesDelete(askCtx, projectID)
	if err != nil {
		return fmt.Errorf("look whether the project's job keeps a delete away: %w", err)
	}
	if refuses {
		return fmt.Errorf(errForProjectFmt, ErrProjectOperationRunning, projectID)
	}
	return nil
}

// ClaimPromotionRunner is the inner claimer's: it is a key of its own and says only that a run is alive.
func (c *OpenJobClaimer) ClaimPromotionRunner(ctx context.Context, projectID string) (func(), bool, error) {
	inner, ok := c.Inner.(promotionRunnerClaimer)
	if !ok {
		return nil, false, errors.New("this claimer runs no promotions")
	}
	return inner.ClaimPromotionRunner(ctx, projectID)
}

// OperationQueue is the lease of the queue's own runner.
const OperationQueue ProjectOperation = "queued work"

// QueueLock is the project's lease for the runner (duework.Runner.Lock). It takes the inner claimer: its own job is open.
func QueueLock(inner ProjectOperationClaimer) func(ctx context.Context, projectID string) (func(), func(context.Context) bool, bool, error) {
	return func(ctx context.Context, projectID string) (func(), func(context.Context) bool, bool, error) {
		watched := watchLease(context.WithoutCancel(ctx))
		release, claimed, err := inner.Claim(watched, projectID, OperationQueue)
		if err != nil || !claimed {
			return nil, nil, !claimed && err == nil, err
		}
		return release, func(context.Context) bool { return ownLeaseAlive(watched) }, false, nil
	}
}
