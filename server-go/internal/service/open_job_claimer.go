package service

import (
	"context"
	"errors"
	"fmt"
)

// OpenJobClaimer is the one place where today's way meets the queue. Every click and every pass that changes a project takes
// its lease here, so a project with an open job is busy for all of them, also while that job waits for a machine or its turn
// and nobody holds the lease. A new operation gets that without writing it.
type OpenJobClaimer struct {
	Inner ProjectOperationClaimer
	// Open says whether the project has an open job on the queue.
	Open func(ctx context.Context, projectID string) (bool, error)
	// Older is asked before what removes or replaces a database: our own one may be older than the work done.
	Older RemovalGate
}

// OperationDeletionChange is a delete taken back, or another choice for its backups. It is not a delete: beside an open job it
// is busy, for the job would go on with what it was told before, and delete what the customer has just kept.
const OperationDeletionChange ProjectOperation = "deletion change"

// replaces are the operations that go by our rows and remove or replace a customer's database, or promise that it stays.
var replaces = map[ProjectOperation]bool{OperationDeletion: true, OperationDeletionChange: true, OperationRestore: true, OperationRollbackRetry: true, OperationMajorUpgrade: true}

// Claim takes the lease first and looks then, so a job saved in between is seen or waits for this lease. A delete is let
// through: it takes over any open job, whose row goes with the project's rows.
func (c *OpenJobClaimer) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	if replaces[op] && !c.Older.mayRemove(ctx) {
		return nil, false, ErrPlatformDatabaseOlder
	}
	release, claimed, err := c.Inner.Claim(ctx, projectID, op)
	if err != nil || !claimed || op == OperationDeletion {
		return release, claimed, err
	}
	open, err := c.Open(ctx, projectID)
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
