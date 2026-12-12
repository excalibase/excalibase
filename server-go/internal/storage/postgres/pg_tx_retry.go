package postgres

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/lib/pq"
)

// SQLSTATEs of a transaction Postgres aborted to let another one through; the same work may succeed when run again.
const (
	deadlockDetected     = "40P01"
	serializationFailure = "40001"
)

// txRetry bounds how often a whole transaction runs again after a conflict, and the first wait between runs.
type txRetry struct {
	attempts int
	backoff  time.Duration
}

// undoRetry lets an undo through writes that keep taking its locks in another order.
var undoRetry = txRetry{attempts: 5, backoff: 20 * time.Millisecond}

func isTxConflict(err error) bool {
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		return false
	}
	return pqErr.Code == deadlockDetected || pqErr.Code == serializationFailure
}

// wait is the pause before run attempt+1: the backoff doubled per attempt, plus up to as much again at random,
// so two undos that clashed do not clash again in step.
func (retry txRetry) wait(attempt int) time.Duration {
	base := retry.backoff << (attempt - 1)
	return base + rand.N(base+1)
}

// retryConflicts runs run, a whole transaction, again while Postgres aborts it as a deadlock or a serialization
// failure, up to retry.attempts runs. run must write nothing outside its transaction: an aborted run left nothing.
func retryConflicts[T any](ctx context.Context, retry txRetry, run func() (T, error)) (T, error) {
	for attempt := 1; ; attempt++ {
		result, err := run()
		if err == nil || attempt >= retry.attempts || !isTxConflict(err) {
			return result, err
		}
		timer := time.NewTimer(retry.wait(attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			var zero T
			return zero, errors.Join(ctx.Err(), err)
		case <-timer.C:
		}
	}
}
