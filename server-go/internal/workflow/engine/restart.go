package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/plan"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
)

// Restart reopens a failed or killed run from where it failed, on the revision it
// started with. It is held to the workflow's limit like a new run, but never
// replaces a running one.
func (e *Engine) Restart(ctx context.Context, projectID, executionID, actor string) error {
	running, err := e.gate.CheckRunning(ctx, projectID)
	if err != nil {
		return fmt.Errorf("can the project run now: %w", err)
	}
	if !running {
		return ErrNotServable
	}
	return e.store.RestartExecution(ctx, projectID, executionID,
		func(snap model.Snapshot, active []model.ActiveExecution) (model.Restart, error) {
			return e.reopen(snap, active, actor)
		})
}

func (e *Engine) reopen(snap model.Snapshot, active []model.ActiveExecution, actor string) (model.Restart, error) {
	var none model.Restart
	if s := snap.Execution.State; s != model.ExecutionFailed && s != model.ExecutionKilled {
		return none, model.ErrNotRestartable
	}
	def, err := definitionOf(snap.Revision)
	if err != nil {
		return none, err
	}
	out := model.Restart{State: model.ExecutionRunning, Actor: actor}
	if admission := admit(def, active); admission.Queue {
		out.State = model.ExecutionQueued
	} else if admission.Reject || len(admission.CancelIDs) > 0 {
		return none, model.ErrConcurrencyLimit
	}
	if def.TimeoutSeconds > 0 {
		at := e.now().Add(time.Duration(def.TimeoutSeconds) * time.Second)
		out.DeadlineAt = &at
	}
	byKey := tasksByKey(def)
	for i, node := range plan.Restart(nodesOf(def, snap.Tasks)) {
		run := snap.Tasks[i]
		if node.State == plan.State(run.State) && node.State != plan.Dormant {
			continue
		}
		out.Tasks = append(out.Tasks, model.RestartTask{ID: run.ID, State: model.TaskState(node.State), Tries: tries(byKey[run.Key])})
	}
	return out, nil
}

// tries is how often a task is attempted before it has failed.
func tries(t spec.Task) int {
	if t.Retry == nil {
		return 1
	}
	return t.Retry.MaxAttempts
}
