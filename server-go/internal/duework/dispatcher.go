// Package duework runs scheduled work from the shared due_work table (EXC-424).
// Every replica claims due rows under a lease, so work runs once per due window
// without a leader, and a replica that dies hands its rows to another when the
// lease runs out.
package duework

import (
	"context"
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
	Now         func() time.Time
	Logger      *log.Logger
}

// Dispatcher claims due rows and runs their handlers.
type Dispatcher struct {
	cfg  Config
	slot chan struct{}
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
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = cfg.Lease / 4
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	return &Dispatcher{cfg: cfg, slot: make(chan struct{}, cfg.Concurrency)}
}

// Run claims on every tick until the context ends, then waits for running handlers.
func (d *Dispatcher) Run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			d.Tick(ctx)
		}
	}
}

// Tick claims what is due and runs it, returning when every claimed row is done.
func (d *Dispatcher) Tick(ctx context.Context) {
	free := cap(d.slot) - len(d.slot)
	if free <= 0 {
		return
	}
	rows, err := d.cfg.Store.ClaimDueWork(ctx, d.cfg.Owner, d.cfg.Now(), d.cfg.Lease, min(d.cfg.Limit, free))
	if err != nil {
		d.cfg.Logger.Printf("due work: claim: %v", err)
		return
	}
	var wg sync.WaitGroup
	for _, work := range rows {
		d.slot <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-d.slot }()
			d.runOne(ctx, work)
		}()
	}
	wg.Wait()
}

func (d *Dispatcher) runOne(ctx context.Context, work storage.DueWork) {
	handler, ok := d.cfg.Handlers[work.Kind]
	if !ok {
		d.settle(ctx, work, Outcome{Err: fmt.Errorf("no handler for kind %q", work.Kind)})
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var lost atomic.Bool
	stop := d.keepLease(runCtx, work, cancel, &lost)
	outcome := d.safely(runCtx, handler, work)
	stop()
	if lost.Load() {
		// Another replica owns the row now; reporting would overwrite its work.
		d.cfg.Logger.Printf("due work: %s/%s lost its lease mid-run", work.Kind, work.ProjectID)
		return
	}
	d.settle(ctx, work, outcome)
}

// keepLease renews the lease until stopped; when it cannot, the handler is cancelled.
func (d *Dispatcher) keepLease(ctx context.Context, work storage.DueWork, cancel context.CancelFunc, lost *atomic.Bool) (stop func()) {
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(d.cfg.Heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				ok, err := d.cfg.Store.ExtendDueWork(ctx, work.Kind, work.ProjectID, d.cfg.Owner, d.cfg.Now(), d.cfg.Lease)
				if err != nil {
					d.cfg.Logger.Printf("due work: extend %s/%s: %v", work.Kind, work.ProjectID, err)
					continue
				}
				if !ok {
					lost.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	return func() { close(done); <-finished }
}

func (d *Dispatcher) safely(ctx context.Context, handler Handler, work storage.DueWork) (outcome Outcome) {
	defer func() {
		if r := recover(); r != nil {
			outcome = Outcome{Err: fmt.Errorf("handler panicked: %v", r)}
		}
	}()
	return handler.Handle(ctx, work)
}

// settle writes the outcome with a context that outlives a cancelled run.
func (d *Dispatcher) settle(ctx context.Context, work storage.DueWork, outcome Outcome) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	now := d.cfg.Now()
	var err error
	switch {
	case outcome.Err != nil:
		_, err = d.cfg.Store.FailDueWork(ctx, work.Kind, work.ProjectID, d.cfg.Owner, now.Add(backoff(work.Attempts)), now, outcome.Err.Error())
	case outcome.Delete:
		err = d.cfg.Store.DeleteDueWork(ctx, work.Kind, work.ProjectID)
	case outcome.Release:
		_, err = d.cfg.Store.ReleaseDueWork(ctx, work.Kind, work.ProjectID, d.cfg.Owner)
	default:
		var settled bool
		settled, err = d.cfg.Store.CompleteDueWork(ctx, work.Kind, work.ProjectID, d.cfg.Owner, outcome.Next, now)
		if settled && err == nil && outcome.Then != nil {
			outcome.Then(ctx)
		}
	}
	if err != nil {
		d.cfg.Logger.Printf("due work: settle %s/%s: %v", work.Kind, work.ProjectID, err)
	}
}

// backoff doubles from minBackoff per failed attempt up to maxBackoff.
func backoff(attempts int) time.Duration {
	wait := minBackoff << min(max(attempts-1, 0), 16)
	if wait > maxBackoff || wait <= 0 {
		return maxBackoff
	}
	return wait
}
