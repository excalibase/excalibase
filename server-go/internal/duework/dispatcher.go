// Package duework runs scheduled work from the shared due_work table (EXC-424).
// Every replica claims due rows under a lease, so work runs once per due window
// without a leader, and a replica that dies hands its rows to another when the
// lease runs out.
package duework

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Outcome is what a handler wants done with the row it ran.
type Outcome struct {
	// Next is when the row is due again.
	Next time.Time
	// Delete drops the row: there is nothing left to do for this project.
	Delete bool
	// Release gives the row back without counting an attempt.
	Release bool
	// Settled says the handler wrote the row's end itself, in one transaction with its own data.
	Settled bool
	// Err records a failure; the row retries after a backoff.
	Err error
	// Then runs after the row has been re-armed at Next, on this replica. Work
	// that must happen at most once per window (a backup) goes here, so a crash
	// leaves the window skipped rather than repeated.
	Then func(ctx context.Context)
}

// Handler does one kind of work for one project.
type Handler interface {
	Handle(ctx context.Context, work storage.DueWork) Outcome
}

// Backoff bounds for a failing row, as the old per-project sweep used.
const (
	minBackoff = 5 * time.Second
	maxBackoff = 5 * time.Minute
)

// Config wires a dispatcher.
type Config struct {
	Store    storage.DueWorkStore
	Owner    string
	Handlers map[string]Handler
	// Lease is how long a claim holds a row; Heartbeat how often a running
	// handler renews it. Heartbeat must be well under Lease.
	Lease     time.Duration
	Heartbeat time.Duration
	// Limit caps rows claimed per tick; Concurrency caps handlers in flight on
	// this replica.
	Limit       int
	Concurrency int
	// AtOnce looks for the next row as soon as a place is free, not only on the tick.
	AtOnce bool
	Now    func() time.Time
	Logger *log.Logger
}

// Dispatcher claims due rows and runs their handlers.
type Dispatcher struct {
	cfg      Config
	slot     chan struct{}
	kinds    []string
	inflight sync.WaitGroup
	// claims numbers the claims: each has a lease name of its own, so a late run of this server cannot end its next one.
	claims atomic.Int64
	wake   chan struct{}
	held   sync.Map // key of a row this server runs -> chan struct{}, "look at the lease now"
}

// New builds a dispatcher; zero Limit, Concurrency, Lease and Heartbeat take defaults.
func New(cfg Config) *Dispatcher {
	if cfg.Limit <= 0 {
		cfg.Limit = 32
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 32
	}
	if cfg.Lease <= 0 {
		cfg.Lease = 2 * time.Minute
	}
	if cfg.Heartbeat <= 0 || cfg.Heartbeat >= cfg.Lease {
		cfg.Heartbeat = cfg.Lease / 4
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	kinds := make([]string, 0, len(cfg.Handlers))
	for kind := range cfg.Handlers {
		kinds = append(kinds, kind)
	}
	return &Dispatcher{cfg: cfg, slot: make(chan struct{}, cfg.Concurrency), kinds: kinds, wake: make(chan struct{}, 1)}
}

// Run claims on every tick until the context ends, then waits for the handlers
// still running, a backup's follow-up included (bounded by its own timeout; a
// pod killed sooner skips that window, by design). A slow row never holds up the next tick: each handler owns one
// slot until it is done, and a tick only claims what the free slots allow.
func (d *Dispatcher) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	defer d.inflight.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-d.wake:
		}
		d.Dispatch(ctx)
	}
}

// Wake is for a message from another server: look at the table now, and if the named row runs here, look whether it is
// still ours. A lost, doubled or false message does no harm.
func (d *Dispatcher) Wake(key string) {
	if look, ok := d.held.Load(key); ok {
		ring(look.(chan struct{}))
	}
	ring(d.wake)
}

func ring(bell chan struct{}) {
	select {
	case bell <- struct{}{}:
	default:
	}
}

// Tick claims what is due and runs it, returning when every claimed row is done.
func (d *Dispatcher) Tick(ctx context.Context) {
	d.Dispatch(ctx)
	d.inflight.Wait()
}

// Dispatch claims as many due rows as there are free slots and starts them.
func (d *Dispatcher) Dispatch(ctx context.Context) {
	free := cap(d.slot) - len(d.slot)
	if free <= 0 {
		return
	}
	rows, err := d.cfg.Store.ClaimDueWork(ctx, fmt.Sprintf("%s#%d", d.cfg.Owner, d.claims.Add(1)), d.cfg.Now(), d.cfg.Lease, min(d.cfg.Limit, free), d.kinds)
	if err != nil {
		d.cfg.Logger.Printf("due work: claim: %v", err)
		return
	}
	for _, work := range rows {
		d.slot <- struct{}{}
		d.inflight.Add(1)
		go func() {
			defer d.inflight.Done()
			if d.cfg.AtOnce {
				defer ring(d.wake)
			}
			defer func() { <-d.slot }()
			d.runOne(ctx, work)
		}()
	}
}

// errLeaseLost tells a handler that its row, and not its server, is why it has to stop.
var errLeaseLost = errors.New("the lease was lost")

func (d *Dispatcher) runOne(ctx context.Context, work storage.DueWork) {
	handler, ok := d.cfg.Handlers[work.Kind]
	if !ok {
		d.settle(ctx, work, Outcome{Err: fmt.Errorf("no handler for kind %q", work.Kind)})
		return
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var lost atomic.Bool
	stop := d.keepLease(runCtx, work, time.Now(), func() { cancel(errLeaseLost) }, &lost)
	outcome := d.safely(runCtx, handler, work)
	stop()
	if lost.Load() {
		// Another replica owns the row now; reporting would overwrite its work.
		d.cfg.Logger.Printf("due work: %s/%s lost its lease mid-run", work.Kind, work.ProjectID)
		return
	}
	if !outcome.Settled {
		d.settle(ctx, work, outcome)
	}
}

// keepLease renews the lease until stopped; when it cannot, the handler is cancelled.
func (d *Dispatcher) keepLease(ctx context.Context, work storage.DueWork, claimedAt time.Time, cancel context.CancelFunc, lost *atomic.Bool) (stop func()) {
	done, finished, look := make(chan struct{}), make(chan struct{}), make(chan struct{}, 1)
	d.held.Store(work.ProjectID, look)
	go func() {
		defer close(finished)
		ticker := time.NewTicker(d.cfg.Heartbeat)
		defer ticker.Stop()
		lastRenewed := claimedAt
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
			case <-look:
			}
			renewed, stillHeld := d.renew(ctx, work, lastRenewed)
			if !stillHeld {
				lost.Store(true)
				cancel()
				return
			}
			lastRenewed = renewed
		}
	}()
	return func() { close(done); <-finished; d.held.CompareAndDelete(work.ProjectID, look) }
}

// renew extends the lease once and returns when it was last good. A call that
// hangs is cut off before the point another replica may take the row; an error
// past that point, or a refusal, means the row is no longer ours to act on.
func (d *Dispatcher) renew(ctx context.Context, work storage.DueWork, lastRenewed time.Time) (time.Time, bool) {
	safeUntil := lastRenewed.Add(d.cfg.Lease - d.cfg.Heartbeat)
	issued := time.Now()
	callCtx, endCall := context.WithDeadline(ctx, safeUntil)
	defer endCall()
	ok, err := d.cfg.Store.ExtendDueWork(callCtx, work.Kind, work.ProjectID, work.Owner, d.cfg.Now(), d.cfg.Lease)
	if err != nil {
		d.cfg.Logger.Printf("due work: extend %s/%s: %v", work.Kind, work.ProjectID, err)
		return lastRenewed, time.Now().Before(safeUntil)
	}
	if !ok {
		return lastRenewed, false
	}
	return issued, true
}

func (d *Dispatcher) safely(ctx context.Context, handler Handler, work storage.DueWork) (outcome Outcome) {
	defer func() {
		if r := recover(); r != nil {
			outcome = Outcome{Err: fmt.Errorf("handler panicked: %v", r)}
		}
	}()
	return handler.Handle(ctx, work)
}

// settle writes the outcome with a context that outlives a cancelled run, then
// runs the follow-up, which has no deadline of its own to inherit.
func (d *Dispatcher) settle(ctx context.Context, work storage.DueWork, outcome Outcome) {
	detached := context.WithoutCancel(ctx)
	writeCtx, cancel := context.WithTimeout(detached, 30*time.Second)
	defer cancel()
	now := d.cfg.Now()
	var err error
	settled := true
	switch {
	case outcome.Err != nil:
		_, err = d.cfg.Store.FailDueWork(writeCtx, work.Kind, work.ProjectID, work.Owner, now.Add(backoff(work.Attempts)), now, outcome.Err.Error())
	case outcome.Delete:
		settled, err = d.remove(writeCtx, work, now)
	case outcome.Release:
		_, err = d.cfg.Store.ReleaseDueWork(writeCtx, work.Kind, work.ProjectID, work.Owner)
	default:
		settled, err = d.cfg.Store.CompleteDueWork(writeCtx, work.Kind, work.ProjectID, work.Owner, outcome.Next, now)
	}
	if err != nil {
		d.cfg.Logger.Printf("due work: settle %s/%s: %v", work.Kind, work.ProjectID, err)
		return
	}
	if settled && outcome.Err == nil && !outcome.Delete && !outcome.Release && outcome.Then != nil {
		d.followUp(detached, work, outcome.Then)
	}
}

// remove drops the row unless work was announced during the run, in which case
// the row stays, due now.
func (d *Dispatcher) remove(ctx context.Context, work storage.DueWork, now time.Time) (bool, error) {
	removed, err := d.cfg.Store.RemoveDueWork(ctx, work.Kind, work.ProjectID, work.Owner)
	if err != nil || removed {
		return removed, err
	}
	return d.cfg.Store.CompleteDueWork(ctx, work.Kind, work.ProjectID, work.Owner, now, now)
}

// followUp runs work that must happen once the row is re-armed. A panic in it
// is logged, not allowed to take the process down.
func (d *Dispatcher) followUp(ctx context.Context, work storage.DueWork, then func(context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			d.cfg.Logger.Printf("due work: follow-up of %s/%s panicked: %v", work.Kind, work.ProjectID, r)
		}
	}()
	then(ctx)
}

// backoff doubles from minBackoff per failed attempt up to maxBackoff.
func backoff(attempts int) time.Duration {
	wait := minBackoff << min(max(attempts-1, 0), 16)
	if wait > maxBackoff || wait <= 0 {
		return maxBackoff
	}
	return wait
}
