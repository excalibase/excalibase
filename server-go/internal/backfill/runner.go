package backfill

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
)

// Status of a backfill.
const (
	StatusRunning  = "running"
	StatusWaiting  = "waiting_for_lock"
	StatusDone     = "done"
	StatusStopped  = "stopped"
	StatusFailed   = "failed"
	StatusRejected = "rejected"
)

// Progress is a backfill's place, saved after every batch so it can resume
// from the last committed one. Keys travel as text.
type Progress struct {
	Status  string
	First   string
	Last    string
	HasLast bool
	End     string
	Rows    int64
	Batches int
	Message string
}

// Fraction is how far the key range is covered, or -1 when the keys are not integers.
func (p Progress) Fraction() float64 {
	first, errFirst := strconv.ParseInt(p.First, 10, 64)
	end, errEnd := strconv.ParseInt(p.End, 10, 64)
	if errFirst != nil || errEnd != nil || end <= first {
		return -1
	}
	if !p.HasLast {
		return 0
	}
	last, err := strconv.ParseInt(p.Last, 10, 64)
	if err != nil {
		return -1
	}
	return min(1, float64(last-first+1)/float64(end-first+1))
}

// Target is the database a backfill runs against. Each call is its own
// transaction, committed before it returns.
type Target interface {
	// KeyRange reads the first and last key; found is false for an empty table.
	KeyRange(ctx context.Context) (first, last string, found bool, err error)
	// NextBound is the key BatchSize rows after last; found is false when fewer remain.
	NextBound(ctx context.Context, last string, hasLast bool, end string) (bound string, found bool, err error)
	// Apply runs the statement over (last, bound] and returns the rows it changed.
	Apply(ctx context.Context, last string, hasLast bool, bound string) (int64, error)
	// IsLockTimeout says an error is the database refusing to wait for a lock.
	IsLockTimeout(err error) bool
}

// Store keeps a backfill's progress and carries a stop request to the runner.
type Store interface {
	Save(ctx context.Context, progress Progress) error
	StopRequested(ctx context.Context) (bool, error)
}

// Options tune a run. Sleep is replaceable so tests need not wait.
type Options struct {
	Pause       time.Duration
	LockBackoff time.Duration
	MaxBackoff  time.Duration
	Sleep       func(context.Context, time.Duration) bool
}

const stoppedMessage = "stopped on request"

// ErrStopped says the run ended on a stop request, with progress saved.
var ErrStopped = errors.New("backfill stopped")

// Run walks the key range in batches from where progress left off. A batch
// that cannot get its lock is tried again after a growing wait, since a busy
// table is not a failure; any other error ends the run as failed.
func Run(ctx context.Context, target Target, store Store, progress Progress, opts Options) (Progress, error) {
	opts = opts.withDefaults()
	progress, err := begin(ctx, target, store, progress)
	if err != nil || progress.Status == StatusDone {
		return progress, err
	}
	backoff := opts.LockBackoff
	for {
		var finished bool
		if progress, backoff, finished, err = step(ctx, target, store, progress, backoff, opts); finished {
			return progress, err
		}
	}
}

// step is one batch, or one wait for a lock; finished says the run is over.
func step(ctx context.Context, target Target, store Store, progress Progress, backoff time.Duration, opts Options) (Progress, time.Duration, bool, error) {
	if stop, err := shouldStop(ctx, store); stop || err != nil {
		ended, endErr := finish(ctx, store, progress, StatusStopped, stoppedMessage, errOr(err, ErrStopped))
		return ended, backoff, true, endErr
	}
	rows, bound, err := batch(ctx, target, progress)
	switch {
	case err == nil:
		return afterBatch(ctx, store, advance(progress, bound, rows), opts)
	case ctx.Err() != nil:
		ended, endErr := finish(ctx, store, progress, StatusStopped, stoppedMessage, ctx.Err())
		return ended, backoff, true, endErr
	case target.IsLockTimeout(err):
		waited, next, waitErr := waitForLock(ctx, store, progress, backoff, opts)
		return waited, next, waitErr != nil, waitErr
	}
	failed, failErr := finish(ctx, store, progress, StatusFailed, failureMessage(err), err)
	return failed, backoff, true, failErr
}

// failureMessage is what the backfill's record says stopped it; the caller is given err itself.
func failureMessage(err error) string {
	if text, ok := dbconn.Connection(err); ok {
		log.Printf("backfill: database connection failed: %v", err)
		return text
	}
	return err.Error()
}

// afterBatch saves progress, then pauses before the next batch.
func afterBatch(ctx context.Context, store Store, progress Progress, opts Options) (Progress, time.Duration, bool, error) {
	if progress.Last == progress.End {
		done, err := finish(ctx, store, progress, StatusDone, "", nil)
		return done, opts.LockBackoff, true, err
	}
	if err := store.Save(ctx, progress); err != nil {
		return progress, opts.LockBackoff, true, err
	}
	if !opts.Sleep(ctx, opts.Pause) {
		stopped, err := finish(ctx, store, progress, StatusStopped, stoppedMessage, ctx.Err())
		return stopped, opts.LockBackoff, true, err
	}
	return progress, opts.LockBackoff, false, nil
}

// waitForLock says the batch is waiting, sleeps, and grows the wait; it
// returns an error when the run ended during the wait.
func waitForLock(ctx context.Context, store Store, progress Progress, backoff time.Duration, opts Options) (Progress, time.Duration, error) {
	progress.Status, progress.Message = StatusWaiting, "waiting for a lock the table is held by"
	if err := store.Save(ctx, progress); err != nil {
		return progress, backoff, err
	}
	if !opts.Sleep(ctx, backoff) {
		stopped, err := finish(ctx, store, progress, StatusStopped, stoppedMessage, ctx.Err())
		return stopped, backoff, err
	}
	return progress, min(backoff*2, opts.MaxBackoff), nil
}

func (o Options) withDefaults() Options {
	if o.LockBackoff <= 0 {
		o.LockBackoff = time.Second
	}
	if o.MaxBackoff < o.LockBackoff {
		o.MaxBackoff = time.Minute
	}
	if o.Sleep == nil {
		o.Sleep = sleep
	}
	return o
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// begin captures the key range on a first run; a resumed one keeps its own end.
func begin(ctx context.Context, target Target, store Store, progress Progress) (Progress, error) {
	if progress.End != "" {
		progress.Status = StatusRunning
		return progress, nil
	}
	first, last, found, err := target.KeyRange(ctx)
	if err != nil {
		return finish2(ctx, store, progress, StatusFailed, err)
	}
	if !found {
		return finish(ctx, store, progress, StatusDone, "the table is empty", nil)
	}
	progress.Status, progress.First, progress.End = StatusRunning, first, last
	return progress, store.Save(ctx, progress)
}

func finish2(ctx context.Context, store Store, progress Progress, status string, cause error) (Progress, error) {
	return finish(ctx, store, progress, status, cause.Error(), cause)
}

func shouldStop(ctx context.Context, store Store) (bool, error) {
	if ctx.Err() != nil {
		return true, nil
	}
	return store.StopRequested(ctx)
}

func errOr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

// batch finds the next bound and applies the statement up to it.
func batch(ctx context.Context, target Target, progress Progress) (rows int64, bound string, err error) {
	bound, found, err := target.NextBound(ctx, progress.Last, progress.HasLast, progress.End)
	if err != nil {
		return 0, "", fmt.Errorf("find the next batch: %w", err)
	}
	if !found {
		bound = progress.End
	}
	rows, err = target.Apply(ctx, progress.Last, progress.HasLast, bound)
	return rows, bound, err
}

func advance(progress Progress, bound string, rows int64) Progress {
	progress.Last, progress.HasLast = bound, true
	progress.Rows += rows
	progress.Batches++
	progress.Status, progress.Message = StatusRunning, ""
	return progress
}

// finish saves the closing state with a context that outlives a cancelled run.
func finish(ctx context.Context, store Store, progress Progress, status, message string, cause error) (Progress, error) {
	progress.Status, progress.Message = status, message
	if err := store.Save(context.WithoutCancel(ctx), progress); err != nil {
		return progress, errors.Join(cause, err)
	}
	return progress, cause
}
