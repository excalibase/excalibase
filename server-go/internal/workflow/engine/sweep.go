package engine

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/plan"
)

const (
	attemptLost = "LOST"
	// lostTries is the least number of claims a step without side effects gets
	// before a lost lease fails it: a replaced replica is not the task's fault,
	// and a task that kills the server still ends.
	lostTries  = 3
	lostError  = "the server running the task stopped"
	overdueMsg = "the run passed its timeout"
)

// reap takes back the tasks of replicas that stopped renewing their lease.
func (e *Engine) reap(ctx context.Context) error {
	refs, err := e.store.ExpiredLeases(ctx, e.now(), sweepLimit)
	if err != nil {
		return err
	}
	var problems []error
	for _, ref := range refs {
		problems = append(problems, e.reapOne(ctx, ref))
	}
	return errors.Join(problems...)
}

func (e *Engine) reapOne(ctx context.Context, ref model.TaskRef) error {
	var done model.ExecutionRef
	err := e.store.Decide(ctx, ref.ProjectID, ref.ExecutionID, func(snap model.Snapshot) (model.Changes, error) {
		run, expired := e.expiredRun(snap, ref.TaskRunID)
		if !expired {
			return model.Changes{}, nil
		}
		ch, err := e.lost(snap, run)
		if ch.ExecutionState.Terminal() {
			done = model.ExecutionRef{ProjectID: ref.ProjectID, WorkflowID: snap.Execution.WorkflowID, ID: ref.ExecutionID}
		}
		return ch, err
	})
	if err == nil && done.ID != "" {
		return e.promote(ctx, done)
	}
	return err
}

// expiredRun reads the lease again under the lock: the task may have finished or
// been renewed since it was listed.
func (e *Engine) expiredRun(snap model.Snapshot, taskRunID string) (model.TaskRun, bool) {
	for _, run := range snap.Tasks {
		if run.ID == taskRunID {
			expired := run.State == model.TaskState(plan.Running) &&
				run.LeaseExpiresAt != nil && run.LeaseExpiresAt.Before(e.now())
			return run, expired
		}
	}
	return model.TaskRun{}, false
}

// lost decides what becomes of a task whose replica went away.
func (e *Engine) lost(snap model.Snapshot, run model.TaskRun) (model.Changes, error) {
	def, err := definitionOf(snap.Revision)
	if err != nil {
		return model.Changes{}, err
	}
	killing := snap.Execution.State == model.ExecutionKilling
	change := model.TaskChange{ID: run.ID, State: model.TaskState(plan.Failed), Error: lostError,
		AttemptState: attemptLost, AttemptError: lostError}
	if killing {
		change.State = model.TaskState(plan.Killed)
	} else {
		tries := max(run.MaxAttempts, lostTries)
		if sideEffects(run.Type) {
			tries = run.MaxAttempts
		}
		e.retryOrEnd(tasksByKey(def)[run.Key], run, &change, tries)
	}
	ch := model.Changes{Actor: actorSystem, Tasks: []model.TaskChange{change}}
	if change.State != model.TaskState(plan.Queued) {
		decide(def, snap, &ch, killing)
	}
	return ch, nil
}

// expire kills the runs that passed their timeout.
func (e *Engine) expire(ctx context.Context) error {
	refs, err := e.store.OverdueExecutions(ctx, e.now(), sweepLimit)
	if err != nil {
		return err
	}
	var problems []error
	for _, ref := range refs {
		problems = append(problems, e.kill(ctx, ref.ProjectID, ref.ID, actorSystem, overdueMsg))
	}
	return errors.Join(problems...)
}

func (e *Engine) promoteAll(ctx context.Context) error {
	refs, err := e.store.QueuedWorkflows(ctx, sweepLimit)
	if err != nil {
		return err
	}
	var problems []error
	for _, ref := range refs {
		problems = append(problems, e.promote(ctx, ref))
	}
	return errors.Join(problems...)
}

// Kill ends a run: what has not started is killed at once, what is running ends
// when it reports. Killing an ended run does nothing.
func (e *Engine) Kill(ctx context.Context, projectID, executionID, actor string) error {
	return e.kill(ctx, projectID, executionID, actor, "")
}

func (e *Engine) kill(ctx context.Context, projectID, executionID, actor, why string) error {
	var done model.ExecutionRef
	err := e.store.Decide(ctx, projectID, executionID, func(snap model.Snapshot) (model.Changes, error) {
		if snap.Execution.State.Terminal() {
			return model.Changes{}, nil
		}
		def, err := definitionOf(snap.Revision)
		if err != nil {
			return model.Changes{}, err
		}
		ch := model.Changes{Actor: actor, ExecutionState: model.ExecutionKilling, ExecutionError: why}
		decide(def, snap, &ch, true)
		if ch.ExecutionState.Terminal() {
			done = model.ExecutionRef{ProjectID: projectID, WorkflowID: snap.Execution.WorkflowID, ID: executionID}
		}
		return ch, nil
	})
	if err == nil && done.ID != "" {
		return e.promote(ctx, done)
	}
	return err
}
