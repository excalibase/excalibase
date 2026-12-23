package engine

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workqueue"
)

const (
	defaultPoll        = time.Second
	defaultLease       = time.Minute
	defaultConcurrency = 32
	// perProjectClaim keeps one project from taking every slot of a tick.
	perProjectClaim = 5
	sweepLimit      = 100
	// holdDelay is how long a task waits when the platform cannot run it now.
	holdDelay   = time.Minute
	writeWindow = 30 * time.Second
	actorSystem = "system"
)

// Config wires an Engine. Store, Secrets, Gate and Evaluator are required.
type Config struct {
	Store       Store
	Secrets     SecretSource
	Gate        Gate
	Evaluator   Evaluator
	Functions   FunctionCaller // optional: without it function.call steps fail
	Schedules   ScheduleStore  // optional: without it nothing fires by schedule
	Logger      *slog.Logger
	Now         func() time.Time
	Poll, Lease time.Duration
	Concurrency int // tasks in flight on this replica
}

// Engine runs workflows.
type Engine struct {
	store       Store
	secrets     SecretSource
	gate        Gate
	evaluator   Evaluator
	functions   FunctionCaller
	schedules   ScheduleStore
	log         *slog.Logger
	now         func() time.Time
	poll, lease time.Duration
	slots       *workqueue.Semaphore
	concurrency int
	inFlight    sync.WaitGroup
	steps       map[string]step
	jitter      func(time.Duration) time.Duration
}

// New makes an engine; zero settings take the defaults.
func New(c Config) (*Engine, error) {
	if c.Store == nil || c.Secrets == nil || c.Gate == nil || c.Evaluator == nil {
		return nil, errors.New("the workflow engine needs a store, a secret source, a gate and an evaluator")
	}
	e := &Engine{
		store: c.Store, secrets: c.Secrets, gate: c.Gate, evaluator: c.Evaluator, functions: c.Functions, schedules: c.Schedules, log: c.Logger, now: c.Now,
		poll: c.Poll, lease: c.Lease, concurrency: c.Concurrency, steps: inProcessSteps(), jitter: halfJitter,
	}
	if e.log == nil {
		e.log = slog.Default()
	}
	if e.now == nil {
		e.now = time.Now
	}
	if e.poll <= 0 {
		e.poll = defaultPoll
	}
	if e.lease <= 0 {
		e.lease = defaultLease
	}
	if e.concurrency <= 0 {
		e.concurrency = defaultConcurrency
	}
	e.slots = workqueue.NewSemaphore(e.concurrency)
	return e, nil
}

// halfJitter is a random wait from half of d up to d.
func halfJitter(d time.Duration) time.Duration {
	if d <= 1 {
		return d
	}
	return d/2 + rand.N(d/2) // NOSONAR: spreading retries, not a secret
}

// Run claims and runs tasks until ctx ends, then waits for those in flight.
func (e *Engine) Run(ctx context.Context) error {
	ticker := time.NewTicker(e.poll)
	defer ticker.Stop()
	defer e.inFlight.Wait()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			e.Tick(ctx)
		}
	}
}

// Tick does one round: lost leases, overdue runs, queued runs, then new claims.
func (e *Engine) Tick(ctx context.Context) {
	e.report("reap lost leases", e.reap(ctx))
	e.report("end overdue runs", e.expire(ctx))
	e.report("start queued runs", e.promoteAll(ctx))
	if e.schedules != nil {
		e.report("read schedules", e.syncSchedules(ctx))
		e.report("fire schedules", e.fireSchedules(ctx))
	}
	e.report("claim tasks", e.dispatch(ctx))
}

func (e *Engine) report(what string, err error) {
	if err != nil {
		e.log.Error("workflow: "+what, "err", err)
	}
}

// dispatch claims as many tasks as there are free slots and runs each.
func (e *Engine) dispatch(ctx context.Context) error {
	free := e.concurrency - e.slots.InUse()
	if free <= 0 {
		return nil
	}
	claims, err := e.store.ClaimTasks(ctx, model.ClaimRequest{
		Now: e.now(), Limit: free, PerProject: perProjectClaim, Lease: e.lease,
	})
	if err != nil {
		return err
	}
	for _, claim := range claims {
		if err := e.slots.Acquire(ctx); err != nil {
			return err // the lease runs out and another replica takes it
		}
		e.inFlight.Add(1)
		go func() {
			defer e.inFlight.Done()
			defer e.slots.Release()
			// A claimed task is finished even while the server is stopping.
			e.report("run task "+claim.Task.ID, e.runClaim(context.WithoutCancel(ctx), claim))
		}()
	}
	return nil
}

// Wait returns once no task is in flight.
func (e *Engine) Wait() { e.inFlight.Wait() }
