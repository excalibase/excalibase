package duework

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ProjectState is what the platform knows about a project a row names.
type ProjectState int

const (
	// ProjectServable has a database that may be reached now.
	ProjectServable ProjectState = iota
	// ProjectGone is not in the platform any more.
	ProjectGone
	// ProjectPaused exists but its database may not be reached now (paused,
	// provisioning, being restored or deleted).
	ProjectPaused
	// ProjectNoScheduler has no Postgres database to hold scheduler tables
	// (MySQL, or a project without a database).
	ProjectNoScheduler
)

// Sweeper is the per-project work the function handlers run, kept on one
// replica's limits and tenant pools.
type Sweeper interface {
	SweepTasks(ctx context.Context, projectID string) (next time.Time, waiting, present bool, err error)
	SweepCron(ctx context.Context, projectID string) (sweep scheduler.CronSweep, present bool, err error)
}

// HandlerConfig wires the function handlers.
type HandlerConfig struct {
	Sweeper Sweeper
	// State answers what the platform knows of a project; it is asked before a
	// tenant database is touched.
	State func(ctx context.Context, projectID string) (ProjectState, error)
	// Notify wakes another kind's row for the project.
	Notify func(ctx context.Context, kind, projectID string, due time.Time) error
	// Safety is how long until a project with nothing known to be waiting is
	// looked at again; it bounds the delay when a wake-up is lost. Idle is the
	// same for a cron row with no jobs.
	Safety time.Duration
	Idle   time.Duration
	Now    func() time.Time
}

func (c HandlerConfig) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

type taskHandler struct{ cfg HandlerConfig }
type cronHandler struct{ cfg HandlerConfig }

// NewTaskHandler drains one project's scheduled tasks.
func NewTaskHandler(cfg HandlerConfig) Handler { return taskHandler{cfg} }

// NewCronHandler walks one project's cron registry.
func NewCronHandler(cfg HandlerConfig) Handler { return cronHandler{cfg} }

// gate decides whether the tenant database may be opened. A non-nil outcome is
// the answer instead.
func (c HandlerConfig) gate(ctx context.Context, projectID string) *Outcome {
	state, err := c.State(ctx, projectID)
	switch {
	case err != nil:
		return &Outcome{Err: fmt.Errorf("read project: %w", err)}
	case state == ProjectGone || state == ProjectNoScheduler:
		return &Outcome{Delete: true}
	case state == ProjectPaused:
		return &Outcome{Next: c.now().Add(c.Safety)}
	}
	return nil
}

func (h taskHandler) Handle(ctx context.Context, work storage.DueWork) Outcome {
	if out := h.cfg.gate(ctx, work.ProjectID); out != nil {
		return *out
	}
	next, waiting, present, err := h.cfg.Sweeper.SweepTasks(ctx, work.ProjectID)
	switch {
	case err != nil:
		return Outcome{Err: err}
	case !present:
		return Outcome{Delete: true}
	case !waiting:
		return Outcome{Next: h.cfg.now().Add(h.cfg.Safety)}
	}
	// A task far in the future must not park the row beyond the safety interval,
	// or a lost wake-up would no longer be bounded by it.
	return Outcome{Next: earliest(next, h.cfg.now().Add(h.cfg.Safety))}
}

func (h cronHandler) Handle(ctx context.Context, work storage.DueWork) Outcome {
	if out := h.cfg.gate(ctx, work.ProjectID); out != nil {
		return *out
	}
	sweep, present, err := h.cfg.Sweeper.SweepCron(ctx, work.ProjectID)
	switch {
	case err != nil:
		return Outcome{Err: err}
	case !present:
		return Outcome{Delete: true}
	}
	// A task the walk just queued is a function_tasks row's business; waking it
	// must succeed or the run is retried, because the enqueue already happened
	// and the task row would otherwise wait for its safety interval.
	if !sweep.Enqueued.IsZero() {
		if err := h.cfg.Notify(ctx, storage.DueFunctionTasks, work.ProjectID, sweep.Enqueued); err != nil {
			return Outcome{Err: fmt.Errorf("wake task row: %w", err)}
		}
	}
	if sweep.Failures > 0 {
		return Outcome{Err: fmt.Errorf("%d cron jobs could not be enqueued", sweep.Failures)}
	}
	if sweep.Next.IsZero() {
		return Outcome{Next: h.cfg.now().Add(h.cfg.Idle)}
	}
	return Outcome{Next: sweep.Next}
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
