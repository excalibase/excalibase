package importrun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

const (
	// SyncWait is how long a request waits for its import before it answers 202 and leaves it running.
	SyncWait       = 20 * time.Second
	heartbeatEvery = 30 * time.Second
	// leaseTTL is how long a run may be silent before the reaper takes its server for stopped.
	leaseTTL = 90 * time.Second
	// giveUp is how long a silent run waits for its project's database before its outcome is called unknown.
	giveUp        = time.Hour
	defaultLimit  = 15 * time.Minute
	recordTimeout = 10 * time.Second
	settleTries   = 3
)

// Work loads the rows. It calls hooks.Begun before it writes anything.
type Work func(ctx context.Context, hooks tableimport.Hooks) (tableimport.Result, error)

var (
	errStopped = errors.New("the import was stopped by an internal error")
	errDropped = errors.New("the request was dropped before the import was accepted")
)

// Runner runs the imports of this replica and settles those a stopped one left.
type Runner struct {
	store    Store
	probe    Probe
	describe func(error) Failure

	limit, syncWait, heartbeatEvery time.Duration

	mu      sync.Mutex
	held    map[string]bool
	running sync.WaitGroup

	// settledLate is told of a run whose outcome was learnt without its work's answer.
	settledLate func(context.Context, Run)
}

func NewRunner(store Store, probe Probe, describe func(error) Failure) *Runner {
	return &Runner{store: store, probe: probe, describe: describe, held: map[string]bool{},
		limit: defaultLimit, syncWait: SyncWait, heartbeatEvery: heartbeatEvery}
}

// WithLimit sets how long one import may run.
func (r *Runner) WithLimit(limit time.Duration) *Runner {
	r.limit = limit
	return r
}

// OnLateOutcome sets what is told of a run whose outcome its work could not know: its answer was lost, or it
// was settled by the reaper.
func (r *Runner) OnLateOutcome(tell func(context.Context, Run)) *Runner {
	r.settledLate = tell
	return r
}

func (r *Runner) tellLate(ctx context.Context, run Run) {
	if r.settledLate == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	r.settledLate(ctx, run)
}

// Unsettled reports an import into the table whose outcome is not recorded yet.
func (r *Runner) Unsettled(ctx context.Context, projectID, schema, table string) (bool, error) {
	return r.store.Unsettled(ctx, projectID, schema, table)
}

// Handle is one started run. run and err are read only after done closes.
type Handle struct {
	r     *Runner
	first Run
	done  chan struct{}
	run   Run
	err   error
	// abandon stops the work of a run no caller was told to come back for.
	abandon context.CancelCauseFunc

	mu                sync.Mutex
	accepted, closing bool
}

func newID(now time.Time) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return "imp-" + now.UTC().Format("20060102-150405.000000") + "-" + hex.EncodeToString(random), nil
}

// Start records run as RUNNING and runs work apart from ctx's cancellation, which only Await applies. done is called once the work has ended.
// A run that cannot be recorded is not started, and done is not called.
func (r *Runner) Start(ctx context.Context, run Run, work Work, done func()) (*Handle, error) {
	now := time.Now()
	id, err := newID(now)
	if err != nil {
		return nil, fmt.Errorf("name the import: %w", err)
	}
	run.ID, run.Status, run.StartedAt, run.HeartbeatAt = id, Running, stamp(now), stamp(now)
	if err := r.store.Insert(ctx, run); err != nil {
		return nil, fmt.Errorf("record the import: %w", err)
	}
	r.mu.Lock()
	r.held[id] = true
	r.mu.Unlock()
	r.running.Add(1)
	workCtx, abandon := context.WithCancelCause(context.WithoutCancel(ctx))
	handle := &Handle{r: r, first: run, done: make(chan struct{}), abandon: abandon}
	go r.execute(context.WithoutCancel(ctx), workCtx, handle, work, done)
	return handle, nil
}

// Await is the request's answer: the settled run and the work's own error when it ends within the wait, else the
// RUNNING run, now accepted, and false. So is a run whose outcome could not be read, which the reaper settles. A
// request dropped before then stops the work and waits for it to end.
func (h *Handle) Await(ctx context.Context, async bool) (Run, error, bool) {
	wait := h.r.syncWait
	if async {
		wait = 0
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-h.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	select {
	case <-h.done:
		return h.outcome()
	default:
	}
	if ctx.Err() != nil {
		h.abandon(errDropped)
	} else if h.accept() {
		h.markAccepted(ctx)
		run := h.first
		run.Accepted = true
		return run, nil, false
	}
	<-h.done
	return h.outcome()
}

// outcome is what the ended work came to. A run still RUNNING has not ended for its caller.
func (h *Handle) outcome() (Run, error, bool) {
	if h.run.Status == Running {
		return h.run, nil, false
	}
	return h.run, h.err, true
}

// accept leaves the run to go on without its request; false when its work has ended, so the answer is the result.
func (h *Handle) accept() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.accepted = !h.closing
	return h.accepted
}

// close ends the time in which the run can be accepted, and says whether it was.
func (h *Handle) close() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closing = true
	return h.accepted
}

// markAccepted records it while the run is still RUNNING; the settled record carries it either way.
func (h *Handle) markAccepted(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if _, err := h.r.store.MarkAccepted(ctx, h.first.ProjectID, h.first.ID); err != nil {
		log.Printf("WARN: table import %s of %s: record that it was accepted: %v", h.first.ID, h.first.ProjectID, err)
	}
}

// Wait waits until every run of this replica has ended, or ctx ends; false means runs are still going.
func (r *Runner) Wait(ctx context.Context) bool {
	finished := make(chan struct{})
	go func() {
		r.running.Wait()
		close(finished)
	}()
	select {
	case <-finished:
		return true
	case <-ctx.Done():
		return false
	}
}

// execute runs work under workCtx; ctx, which nothing cancels, is what the outcome is checked and recorded under.
func (r *Runner) execute(ctx, workCtx context.Context, h *Handle, work Work, done func()) {
	defer func() {
		r.mu.Lock()
		delete(r.held, h.first.ID)
		r.mu.Unlock()
		done()
		close(h.done)
		r.running.Done()
	}()
	defer h.abandon(nil)
	runCtx, cancel := context.WithTimeout(workCtx, r.limit)
	defer cancel()
	stopBeat := r.startHeartbeat(h.first, cancel)
	final := h.first
	hooks := tableimport.Hooks{Tag: tagPrefix + final.ID, RunID: final.ID, Begun: func(ctx context.Context, txID string) error {
		recorded, err := r.store.SetTx(ctx, final.ProjectID, final.ID, txID)
		if err != nil {
			return fmt.Errorf("record the import's transaction: %w", err)
		}
		if !recorded {
			return errStopped
		}
		final.TxID = txID
		return nil
	}}
	result, err := guarded(runCtx, work, hooks)
	stopBeat()
	h.run, h.err = r.conclude(ctx, runCtx, final, result, err)
	if h.run.Status == Failed && errors.Is(context.Cause(runCtx), errDropped) {
		h.run.Error = droppedUnsaved
	}
	h.run.Accepted = h.close()
	// A run whose outcome is not known yet stays RUNNING in the store, for the reaper, and its caller is told so.
	if h.run.Status == Running {
		h.run.Accepted, h.run.Checking = true, true
		r.markChecking(ctx, h.run)
		return
	}
	r.save(ctx, h.run)
	// After a lost answer the work could not know how it ended; after a refusal it could.
	if err != nil && (h.run.Status == Completed || final.TxID != "" && !r.describe(err).Known) {
		r.tellLate(ctx, h.run)
	}
}

// markChecking leaves the record's heartbeat as it was: the reaper's hour counts from it.
func (r *Runner) markChecking(ctx context.Context, run Run) {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	if _, err := r.store.MarkChecking(ctx, run.ProjectID, run.ID); err != nil {
		log.Printf("WARN: table import %s of %s: record that it is being checked: %v", run.ID, run.ProjectID, err)
	}
}

// guarded turns a panic of the work into an error: it must not end the process.
func guarded(ctx context.Context, work Work, hooks tableimport.Hooks) (result tableimport.Result, err error) {
	defer func() {
		if cause := recover(); cause != nil {
			log.Printf("ERROR: table import panicked: %v\n%s", cause, debug.Stack())
			err = errStopped
		}
	}()
	return work(ctx, hooks)
}

// conclude settles what the run says. An error that does not itself prove nothing was saved is checked against the
// transaction: a commit whose answer was lost is a completed import.
func (r *Runner) conclude(ctx, runCtx context.Context, run Run, result tableimport.Result, err error) (Run, error) {
	run.FinishedAt = stamp(time.Now())
	if err == nil {
		run.Status, run.Rows = Completed, result.Rows
		return run, nil
	}
	failure := r.describe(err)
	run.Status, run.Error, run.ErrorStatus, run.RowErrors = Failed, failure.Message, failure.Status, failure.RowErrors
	if failure.Known {
		return run, err
	}
	log.Printf("ERROR: table import %s of %s: %v", run.ID, run.ProjectID, err)
	if run.TxID != "" {
		probeCtx, cancel := context.WithTimeout(ctx, recordTimeout)
		defer cancel()
		switch status, probeErr := r.probe.TxStatus(probeCtx, run.ProjectID, run.TxID); {
		case probeErr == nil && status == txCommitted:
			run.Status, run.Error, run.ErrorStatus, run.Rows = Completed, "", 0, result.Rows
			return run, nil
		case probeErr != nil || status != txAborted:
			// A database restarting or pausing answers later: the reaper asks again, as for a stopped server's run.
			run.Status, run.Error, run.ErrorStatus, run.FinishedAt = Running, "", 0, nil
			return run, err
		}
	}
	run.Error = stoppedUnsaved
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		run.Error = fmt.Sprintf("This import ran longer than %s and was stopped. Nothing was imported. Split the file into smaller ones.", schema.DescribeLimit(r.limit))
	}
	return run, err
}

// save writes the settled run. Row values are the customer's data and are not kept. A save that fails leaves the
// run RUNNING, and the reaper settles it from its transaction.
func (r *Runner) save(ctx context.Context, run Run) {
	rowErrors := make([]tableimport.RowError, len(run.RowErrors))
	for i, row := range run.RowErrors {
		row.Value = ""
		rowErrors[i] = row
	}
	run.RowErrors = rowErrors
	var err error
	for try := 0; try < settleTries; try++ {
		saveCtx, cancel := context.WithTimeout(ctx, recordTimeout)
		var settled bool
		settled, err = r.store.Settle(saveCtx, run)
		cancel()
		if err == nil {
			if !settled {
				log.Printf("WARN: table import %s of %s ended %s, but its record was settled already", run.ID, run.ProjectID, run.Status)
			}
			return
		}
		time.Sleep(time.Second)
	}
	log.Printf("ERROR: table import %s of %s ended %s and was not recorded: %v", run.ID, run.ProjectID, run.Status, err)
}

// startHeartbeat proves the run alive until the returned call. Two failed writes in a row, or a run settled by
// another replica, stop the work.
func (r *Runner) startHeartbeat(run Run, stop context.CancelFunc) func() {
	quit, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(r.heartbeatEvery)
		defer ticker.Stop()
		for failures := 0; failures < 2; {
			select {
			case <-quit:
				return
			case <-ticker.C:
			}
			ctx, cancel := context.WithTimeout(context.Background(), recordTimeout)
			running, err := r.store.Heartbeat(ctx, run.ProjectID, run.ID, time.Now())
			cancel()
			switch {
			case err != nil:
				failures++
			case !running:
				failures = 2
			default:
				failures = 0
			}
		}
		stop()
	}()
	return func() {
		close(quit)
		<-stopped
	}
}

// Get is one run of the project, or nil.
func (r *Runner) Get(ctx context.Context, projectID, id string) (*Run, error) {
	return r.store.Get(ctx, projectID, id)
}

// Recent is the project's newest runs, newest first.
func (r *Runner) Recent(ctx context.Context, projectID string, limit int) ([]Run, error) {
	return r.store.Recent(ctx, projectID, limit)
}
