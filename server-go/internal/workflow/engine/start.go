package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/plan"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workqueue"
)

// Errors Start answers with, besides those of the store and *spec.InputError.
var (
	ErrDisabled    = errors.New("the workflow is disabled")
	ErrNotServable = errors.New("the project cannot run workflows now")
	ErrBadRequest  = errors.New("the run request is too large")
)

const (
	maxPayloadBytes = 64 << 10
	maxKeyLength    = 200
)

// StartRequest asks for one run. Every kind of trigger starts through it.
type StartRequest struct {
	ProjectID, WorkflowID string
	TriggerKind           string
	TriggerKey            string
	TriggerPayload        map[string]any // read as trigger.*, never as inputs
	Inputs                map[string]any
	IdempotencyKey        string
	StartedBy             string
}

// Start stores a run of the workflow's current revision. created is false when
// the idempotency key already has one, which is returned.
func (e *Engine) Start(ctx context.Context, req StartRequest) (model.Execution, bool, error) {
	var none model.Execution
	wf, err := e.store.GetWorkflow(ctx, req.ProjectID, req.WorkflowID)
	if err != nil {
		return none, false, err
	}
	if !wf.Enabled {
		return none, false, ErrDisabled
	}
	running, err := e.gate.CheckRunning(ctx, req.ProjectID)
	if err != nil {
		return none, false, fmt.Errorf("can the project run now: %w", err)
	}
	if !running {
		return none, false, ErrNotServable
	}
	def, err := e.definition(ctx, req.ProjectID, wf.ID, wf.CurrentRevision)
	if err != nil {
		return none, false, err
	}
	n, err := e.newExecution(req, wf.CurrentRevision, def)
	if err != nil {
		return none, false, err
	}
	var admission model.Admission
	exec, created, err := e.store.StartExecution(ctx, n, func(active []model.ActiveExecution) model.Admission {
		admission = admit(def, active)
		return admission
	})
	if err != nil || !created {
		return exec, created, err
	}
	for _, id := range admission.CancelIDs {
		e.report("cancel a running run", e.kill(ctx, req.ProjectID, id, actorSystem, "replaced by a newer run"))
	}
	return exec, true, nil
}

func (e *Engine) definition(ctx context.Context, projectID, workflowID string, number int) (*spec.Definition, error) {
	rev, err := e.store.GetRevision(ctx, projectID, workflowID, number)
	if err != nil {
		return nil, err
	}
	return definitionOf(rev)
}

// newExecution validates the request and plans the run's task rows.
func (e *Engine) newExecution(req StartRequest, revision int, def *spec.Definition) (model.NewExecution, error) {
	var none model.NewExecution
	inputs, err := spec.ResolveInputs(def, req.Inputs)
	if err != nil {
		return none, err
	}
	encodedInputs, err := json.Marshal(inputs)
	if err != nil {
		return none, fmt.Errorf("inputs: %w", err)
	}
	payload := []byte("{}")
	if len(req.TriggerPayload) > 0 {
		if payload, err = json.Marshal(req.TriggerPayload); err != nil {
			return none, fmt.Errorf("trigger payload: %w", err)
		}
	}
	if len(payload) > maxPayloadBytes || len(req.IdempotencyKey) > maxKeyLength {
		return none, ErrBadRequest
	}
	id, err := newID("wfx_")
	if err != nil {
		return none, err
	}
	now := e.now()
	exec := model.Execution{
		ID: id, ProjectID: req.ProjectID, WorkflowID: req.WorkflowID, Revision: revision,
		State: model.ExecutionRunning, TriggerKind: req.TriggerKind, TriggerKey: req.TriggerKey,
		TriggerPayload: payload, Inputs: encodedInputs, IdempotencyKey: req.IdempotencyKey,
		StartedBy: req.StartedBy, CreatedAt: now,
	}
	if def.TimeoutSeconds > 0 {
		deadline := now.Add(time.Duration(def.TimeoutSeconds) * time.Second)
		exec.DeadlineAt = &deadline
	}
	tasks, err := taskRuns(exec, def)
	return model.NewExecution{Execution: exec, Tasks: tasks}, err
}

func newID(prefix string) (string, error) {
	id, err := workqueue.NewID()
	return prefix + id, err
}

func taskRuns(exec model.Execution, def *spec.Definition) ([]model.TaskRun, error) {
	all := slices.Concat(def.Tasks, def.Errors)
	nodes := make([]plan.Node, len(all))
	for i, t := range all {
		nodes[i] = plan.Node{Key: t.Key, DependsOn: t.DependsOn, ErrorHandler: i >= len(def.Tasks)}
	}
	nodes = plan.Start(nodes)
	out := make([]model.TaskRun, len(all))
	for i, t := range all {
		id, err := newID("wft_")
		if err != nil {
			return nil, err
		}
		attempts := 1
		if t.Retry != nil {
			attempts = t.Retry.MaxAttempts
		}
		out[i] = model.TaskRun{
			ID: id, ProjectID: exec.ProjectID, ExecutionID: exec.ID, Key: t.Key, Type: t.Type,
			ErrorHandler: nodes[i].ErrorHandler, State: model.TaskState(nodes[i].State),
			MaxAttempts: attempts, TimeoutSeconds: t.TimeoutSeconds, AllowFailure: t.AllowFailure,
			AvailableAt: exec.CreatedAt, CreatedAt: exec.CreatedAt,
		}
	}
	return out, nil
}

// admit applies the workflow's concurrency policy to a new run.
func admit(def *spec.Definition, active []model.ActiveExecution) model.Admission {
	if def.MaxConcurrent <= 0 {
		return model.Admission{}
	}
	var running, queued []string
	for _, a := range active {
		if a.State == model.ExecutionQueued {
			queued = append(queued, a.ID)
		} else if a.State != model.ExecutionKilling {
			running = append(running, a.ID)
		}
	}
	// A free slot goes to the runs already waiting, oldest first.
	if len(running) < def.MaxConcurrent && len(queued) == 0 {
		return model.Admission{}
	}
	switch def.ConcurrencyStrategy {
	case spec.StrategyQueue:
		return model.Admission{Queue: true}
	case spec.StrategyCancelRunning:
		return model.Admission{CancelIDs: append(running, queued...)}
	}
	return model.Admission{Reject: true}
}

// promote starts the waiting runs of a workflow while it has free slots, under
// the limit of its current revision.
func (e *Engine) promote(ctx context.Context, ref model.ExecutionRef) error {
	wf, err := e.store.GetWorkflow(ctx, ref.ProjectID, ref.WorkflowID)
	if errors.Is(err, model.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	def, err := e.definition(ctx, ref.ProjectID, wf.ID, wf.CurrentRevision)
	if err != nil {
		return err
	}
	return e.store.PromoteQueued(ctx, ref.ProjectID, ref.WorkflowID, func(active []model.ActiveExecution) []string {
		return pick(def.MaxConcurrent, active)
	})
}

// pick chooses the queued runs that fit, oldest first.
func pick(limit int, active []model.ActiveExecution) []string {
	var queued []model.ActiveExecution
	running := 0
	for _, a := range active {
		if a.State == model.ExecutionQueued {
			queued = append(queued, a)
		} else {
			running++
		}
	}
	slices.SortStableFunc(queued, func(a, b model.ActiveExecution) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if limit > 0 {
		queued = queued[:max(0, min(len(queued), limit-running))]
	}
	ids := make([]string, len(queued))
	for i, q := range queued {
		ids[i] = q.ID
	}
	return ids
}
