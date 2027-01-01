package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// Why a run was stopped from inside, read back from its context.
var (
	errLostContact      = errors.New("lost contact with the platform database")
	errSettledElsewhere = errors.New("the record was settled by another replica")
)

// Sentences a customer reads about a run that was interrupted. The outcome part is only said when it is known:
// the database rolls back a stopped transaction, and an unversioned script may have committed part of its work.
const (
	interruptedRolledBack = "It was rolled back and nothing was applied. Run it again."
	interruptedPartial    = "It may have been partly applied; check your schema before running it again."
	stoppedByOurFault     = "The migration was stopped by an internal error. "
)

const crashLogFormat = "ERROR: migration %s of %s panicked: %v\n%s"

// migrationRun is one migration running in the background of this replica, from its RUNNING record to its result.
type migrationRun struct {
	svc     *MigrationService
	inst    *domain.DatabaseInstance
	req     domain.MigrationRequest
	session migrationSession
	advice  []migrationcheck.Finding
	// id and projectID never change: they are read without mu.
	id        string
	projectID string

	mu     sync.Mutex
	record domain.MigrationRecord
	// commitOf is the transaction saved for a COMMIT about to be sent; only the run's own goroutine touches it.
	commitOf schema.TransactionRef
	// done closes when the result is saved (or given up on) and the lock is released.
	done      chan struct{}
	saveError error

	// abandoned stops the run from settling its record, as a pod that died would not: tests use it.
	abandoned atomic.Bool
	// beatStop ends the heartbeat when it closes; stopBeat closes it once.
	beatStop     chan struct{}
	beatStopOnce sync.Once
}

func (r *migrationRun) stopBeat() { r.beatStopOnce.Do(func() { close(r.beatStop) }) }

func (s *MigrationService) newRun(inst *domain.DatabaseInstance, req domain.MigrationRequest, session migrationSession, record domain.MigrationRecord, advice []migrationcheck.Finding) *migrationRun {
	run := &migrationRun{svc: s, inst: inst, req: req, session: session, advice: advice, record: record, done: make(chan struct{})}
	run.id, run.projectID = record.ID, record.ProjectID
	run.beatStop = make(chan struct{})
	s.runsMu.Lock()
	s.runs[record.ID] = run
	s.runsMu.Unlock()
	s.ending.Add(1)
	return run
}

// reserveRun takes one of the replica's run slots, or says there is none.
func (s *MigrationService) reserveRun() bool {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	if s.reserve >= s.maxRuns {
		return false
	}
	s.reserve++
	return true
}

func (s *MigrationService) releaseRun() {
	s.runsMu.Lock()
	s.reserve--
	s.runsMu.Unlock()
}

func (s *MigrationService) runningCount() int {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	return s.reserve
}

// holdsRun is whether this replica itself runs the migration with that id.
func (s *MigrationService) holdsRun(id string) bool {
	s.runsMu.Lock()
	defer s.runsMu.Unlock()
	_, held := s.runs[id]
	return held
}

// WaitForRuns waits until every run of this replica has ended, or ctx ends; false means runs are still going. A run
// that is still going is not stopped: its heartbeat ends with the process, and the reaper settles it.
func (s *MigrationService) WaitForRuns(ctx context.Context) bool {
	finished := make(chan struct{})
	go func() {
		s.ending.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *migrationRun) snapshot() domain.MigrationRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.record
}

// await is the answer of a request: the final record when the run ends within the wait, else the RUNNING one.
func (s *MigrationService) await(ctx context.Context, run *migrationRun, async bool) (*domain.MigrationRecord, error) {
	if !async {
		timer := time.NewTimer(s.syncWait)
		defer timer.Stop()
		select {
		case <-run.done:
			return run.result()
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	record := run.snapshot()
	return &record, nil
}

// result is the settled record. A migration that applied and could not be recorded is said so, as it always was.
func (r *migrationRun) result() (*domain.MigrationRecord, error) {
	record := r.snapshot()
	if r.saveError != nil && record.Status == migrationStatusApplied {
		return nil, NotRecordedError(record.Version, record.Checksum)
	}
	if r.saveError != nil {
		record.ID = ""
	}
	return &record, nil
}

// execute is the run: name the sessions, run the script under the limit with a heartbeat beside it, save the result,
// and give the lock back. ctx carries the request's values but not its cancellation: the run outlives the request.
func (r *migrationRun) execute(ctx context.Context) {
	s := r.svc
	defer r.finish()
	scriptReturned := false
	defer func() {
		if cause := recover(); cause != nil {
			r.crashed(ctx, cause, scriptReturned)
		}
	}()
	runCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	capped, cancelCap := context.WithTimeout(runCtx, s.statementTimeout+s.runGrace)
	defer cancelCap()
	defer r.stopBeat()
	go r.heartbeat(stop)

	start := time.Now()
	execErr := r.session.Tag(capped, migrationTag(r.record.ID))
	if execErr != nil {
		log.Printf("ERROR: migration %s of %s could not name its database session: %v", r.record.ID, r.record.ProjectID, execErr)
		execErr = errors.New("The migration could not be started and nothing was run. Run it again.")
	} else {
		execErr = r.session.Exec(capped, r.req, s.statementTimeout, r.saveBeforeCommit)
		scriptReturned = true
	}
	execErr = r.explain(capped, runCtx, execErr)
	if r.abandoned.Load() {
		return
	}
	// Before the record is settled: a pod that dies in between leaves the run to the reaper, which tells it again.
	if scriptReturned && r.mayHaveChangedSchema(execErr) {
		s.announceSchemaChange(r.projectID)
	}
	if errors.Is(context.Cause(runCtx), errSettledElsewhere) {
		return
	}
	r.settle(runCtx, execErr, time.Since(start))
}

// How often a run tries to keep its transaction before it gives up on the COMMIT.
const transactionSaveTries = 3

// commitSaveLimit is short because the script's locks are held while it lasts.
const commitSaveLimit = 5 * time.Second

var errCommitNotRecorded = errors.New("The migration was stopped before its commit because the service could not " +
	"record it in time. Nothing was changed. You can run it again.")

// saveBeforeCommit puts the run's transaction on its RUNNING record, so that whoever settles the run after this
// process is gone asks the database and does not guess. An error means COMMIT must not be sent. The wait ends at
// transactionSaveLimit whatever the store does: a write still on its way then can only reach a RUNNING record, where
// it names a transaction that is rolled back, and the run's own settlement replaces it.
func (r *migrationRun) saveBeforeCommit(ctx context.Context, ref schema.TransactionRef) error {
	ctx, cancel := context.WithTimeout(ctx, r.svc.transactionSaveLimit)
	defer cancel()
	answer := make(chan error, 1)
	go func() {
		defer func() {
			if cause := recover(); cause != nil {
				log.Printf(crashLogFormat, r.id, r.projectID, cause, debug.Stack())
				answer <- errCommitNotRecorded
			}
		}()
		answer <- r.saveTransaction(ctx, ref)
	}()
	select {
	case err := <-answer:
		if err == nil {
			r.commitOf = ref
		}
		return err
	case <-ctx.Done():
		log.Printf("ERROR: migration %s of %s: its transaction was not saved within %s, so it is not committed",
			r.id, r.projectID, r.svc.transactionSaveLimit)
		return errCommitNotRecorded
	}
}

// saveTransaction tries the write a few times, and starts none once ctx has ended.
func (r *migrationRun) saveTransaction(ctx context.Context, ref schema.TransactionRef) error {
	s := r.svc
	wait := s.recordBackoff
	for try := 1; ; try++ {
		running, err := s.history.SaveTransaction(ctx, r.projectID, r.id, ref)
		switch {
		case err == nil && running:
			return nil
		case err == nil:
			log.Printf("WARN: migration %s of %s was settled before its COMMIT, which is not sent", r.id, r.projectID)
			return errCommitNotRecorded
		case try >= transactionSaveTries:
			log.Printf("ERROR: migration %s of %s: its transaction could not be saved, so it is not committed: %v", r.id, r.projectID, err)
			return errCommitNotRecorded
		}
		select {
		case <-ctx.Done():
			return errCommitNotRecorded
		case <-time.After(wait):
		}
		wait *= 2
	}
}

// explain turns what stopped a run into a sentence a customer can act on.
func (r *migrationRun) explain(capped, runCtx context.Context, execErr error) error {
	if execErr == nil {
		return nil
	}
	if lost := explainLostCommit(execErr, errors.Is(context.Cause(runCtx), errLostContact)); lost != nil {
		return lost
	}
	switch {
	case errors.Is(context.Cause(runCtx), errLostContact):
		return fmt.Errorf("The migration was stopped because the service lost contact with its own database. %s", r.outcomeSentence())
	case errors.Is(capped.Err(), context.DeadlineExceeded) && runCtx.Err() == nil:
		return &migrationTooLongError{limit: r.svc.statementTimeout}
	}
	return runFailure(r.id, r.projectID, execErr)
}

func (r *migrationRun) outcomeSentence() string {
	if r.snapshot().Atomic {
		return interruptedRolledBack
	}
	return interruptedPartial
}

// migrationTooLongError is a run the time limit for the whole migration stopped.
type migrationTooLongError struct{ limit time.Duration }

func (e *migrationTooLongError) Error() string {
	return fmt.Sprintf("This migration ran longer than %s and was stopped. Split it into smaller steps or run it from your own SQL client.", schema.DescribeLimit(e.limit))
}

// settle saves the final record over the RUNNING one. The save is tried again for as long as settleGiveUp: a
// migration that ran must not be left RUNNING, or the reaper would call it interrupted.
func (r *migrationRun) settle(runCtx context.Context, execErr error, elapsed time.Duration) {
	final := r.snapshot()
	advice, safeSQL := finalAdvice(runCtx, r.inst.DBType, r.req.SQL, r.advice, execErr)
	final.Advice, final.SafeSQL, final.ExecutionTimeMs = advice, safeSQL, elapsed.Milliseconds()
	keepTransaction(&final, execErr)
	settleRecord(&final, execErr, final.StartedAt.Time)
	r.save(runCtx, final)
}

// save puts the final record over the RUNNING one.
func (r *migrationRun) save(runCtx context.Context, final domain.MigrationRecord) {
	s := r.svc
	started := time.Now()
	r.mu.Lock()
	r.record = final
	r.mu.Unlock()

	detached := context.WithoutCancel(runCtx)
	wait := s.recordBackoff
	for {
		attemptCtx, cancel := context.WithTimeout(detached, s.recordTimeout)
		settled, err := s.history.Settle(attemptCtx, final)
		cancel()
		if err == nil {
			if !settled {
				log.Printf("WARN: migration %s of %s ended %s, but its record was settled already", final.ID, final.ProjectID, final.Status)
			}
			return
		}
		if time.Since(started) > s.settleGiveUp {
			log.Printf("ERROR: migration %q of %s ran (%s) but its record was not saved: %v", final.Version, final.ProjectID, final.Status, err)
			r.saveError = err
			return
		}
		time.Sleep(wait)
		wait = min(wait*2, 30*time.Second)
	}
}

// crashed records a run that panicked as FAILED, in our own words: the panic is for the log only. A script that had
// returned may have committed, so no rollback is claimed for it, and one that panicked after its transaction was
// saved may have sent COMMIT, so it is left to be asked about. The advice is dropped rather than worked out again,
// since that may be what panicked.
func (r *migrationRun) crashed(ctx context.Context, cause any, scriptReturned bool) {
	log.Printf(crashLogFormat, r.id, r.projectID, cause, debug.Stack())
	outcome := interruptedPartial
	if !scriptReturned {
		outcome = r.outcomeSentence()
	}
	final := r.snapshot()
	final.Status = migrationStatusFailed
	final.ErrorMessage = stoppedByOurFault + outcome
	final.Output = final.ErrorMessage
	final.AppliedAt, final.Advice, final.SafeSQL, final.Guide = nil, nil, "", ""
	if !scriptReturned && r.commitOf.ID != "" {
		final.OutcomeUnknown = true
		final.TransactionID, final.TransactionDatabase = r.commitOf.ID, r.commitOf.Database
		final.ErrorMessage, final.Output = stoppedByOurFault+commitUnanswered, stoppedByOurFault+commitUnanswered
	}
	if final.OutcomeUnknown || outcome == interruptedPartial {
		r.svc.announceSchemaChange(r.projectID)
	}
	// A store that panics again leaves the row RUNNING for the reaper.
	defer func() {
		if again := recover(); again != nil {
			log.Printf(crashLogFormat, r.id, r.projectID, again, debug.Stack())
		}
	}()
	r.save(ctx, final)
}

// heartbeat writes the run's proof of life. Two writes in a row that fail stop the statement: this pod may be cut off
// from the platform database, where another replica will soon call the run dead and must not find it still going. A
// record that is no longer RUNNING was settled by another replica, and the statement is stopped the same way.
func (r *migrationRun) heartbeat(stop context.CancelCauseFunc) {
	s := r.svc
	// A panic here would end the process; the run stops as one that cannot prove it is alive.
	defer func() {
		if cause := recover(); cause != nil {
			log.Printf(crashLogFormat, r.id, r.projectID, cause, debug.Stack())
			stop(errLostContact)
		}
	}()
	ticker := time.NewTicker(s.heartbeatEvery)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-r.beatStop:
			return
		case <-ticker.C:
		}
		attemptCtx, cancel := context.WithTimeout(context.Background(), s.recordTimeout)
		running, err := s.history.Heartbeat(attemptCtx, r.projectID, r.id, s.now())
		cancel()
		switch {
		case err != nil:
			failures++
			if failures >= 2 {
				stop(errLostContact)
			}
		case !running:
			stop(errSettledElsewhere)
			return
		default:
			failures = 0
		}
	}
}

// finish gives the lock back and frees the run's slot, then lets the request that waits for it answer.
func (r *migrationRun) finish() {
	s := r.svc
	r.closeSession()
	s.runsMu.Lock()
	delete(s.runs, r.id)
	s.reserve--
	s.runsMu.Unlock()
	s.ending.Done()
	close(r.done)
}

// closeSession gives the lock back; a panic while doing so must not keep the slot and the waiting request.
func (r *migrationRun) closeSession() {
	defer func() {
		if cause := recover(); cause != nil {
			log.Printf(crashLogFormat, r.id, r.projectID, cause, debug.Stack())
		}
	}()
	r.session.Close()
}
