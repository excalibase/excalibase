package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/plan"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

const (
	maxOutputBytes = 256 << 10
	maxLogBytes    = 64 << 10
	maxErrorBytes  = 4 << 10
)

// outcome is how one attempt ended, before the retry rule.
type outcome struct {
	state       plan.State // Success, Skipped, Failed, TimedOut, or Queued for a wait
	reason      string
	err         string
	outputs     json.RawMessage
	log         string
	availableAt *time.Time // a wait, which is not a try
}

var errStale = errors.New("this replica no longer holds the task")

// runClaim runs one claimed task and records what happened. An error means
// nothing was recorded: the lease runs out and the reaper takes the task back.
func (e *Engine) runClaim(ctx context.Context, claim model.Claim) error {
	task := claim.Task
	if running, err := e.gate.CheckRunning(ctx, task.ProjectID); err != nil || !running {
		// Not an answer that may end a run: the block can be lifted.
		return e.hold(ctx, claim, "the project cannot run now", err)
	}
	snap, err := e.read(ctx, task.ProjectID, task.ExecutionID)
	if err != nil {
		return err
	}
	def, err := definitionOf(snap.Revision)
	if err != nil {
		return err
	}
	if snap.Execution.State == model.ExecutionKilling {
		return e.complete(ctx, claim, def, outcome{state: plan.Killed}, nil)
	}
	secrets, err := e.secrets.GetAll(task.ProjectID)
	if err != nil {
		return e.hold(ctx, claim, "the project's secrets cannot be read", err)
	}
	runCtx, stop := e.keepLease(ctx, task)
	result, err := e.attempt(runCtx, claim, def, snap, secrets)
	if stop() {
		return fmt.Errorf("task %s: lease lost while running; result dropped", task.ID)
	}
	if err != nil {
		return e.hold(ctx, claim, "expressions cannot be evaluated", err)
	}
	return e.complete(ctx, claim, def, result, tmpl.NewMasker(secrets))
}

// read returns the run under its lock without changing it.
func (e *Engine) read(ctx context.Context, projectID, executionID string) (model.Snapshot, error) {
	var out model.Snapshot
	err := e.store.Decide(ctx, projectID, executionID, func(s model.Snapshot) (model.Changes, error) {
		out = s
		return model.Changes{}, nil
	})
	return out, err
}

// hold puts a claimed task back without spending a try.
func (e *Engine) hold(ctx context.Context, claim model.Claim, why string, cause error) error {
	e.log.Warn("workflow: task held", "task", claim.Task.ID, "why", why, "err", cause)
	at := e.now().Add(holdDelay)
	return e.change(ctx, claim, func(model.Snapshot, model.TaskRun) (model.Changes, error) {
		return model.Changes{Actor: actorSystem, Tasks: []model.TaskChange{{
			ID: claim.Task.ID, State: model.TaskState(plan.Queued), Reason: claim.PriorReason,
			AvailableAt: &at, RefundAttempt: true,
		}}}, nil
	})
}

// change applies a decision about a claimed task only while the claim is ours.
func (e *Engine) change(ctx context.Context, claim model.Claim,
	fn func(model.Snapshot, model.TaskRun) (model.Changes, error),
) error {
	ctx, cancel := context.WithTimeout(ctx, writeWindow)
	defer cancel()
	return e.store.Decide(ctx, claim.Task.ProjectID, claim.Task.ExecutionID, func(s model.Snapshot) (model.Changes, error) {
		for _, t := range s.Tasks {
			if t.ID == claim.Task.ID && t.State == model.TaskState(plan.Running) && t.LeaseToken == claim.Task.LeaseToken {
				return fn(s, t)
			}
		}
		return model.Changes{}, errStale
	})
}

// keepLease renews the claim while a step runs. stop reports whether it was lost.
func (e *Engine) keepLease(ctx context.Context, task model.TaskRun) (context.Context, func() bool) {
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	finished := make(chan struct{})
	var lost atomic.Bool
	go func() {
		defer close(finished)
		ticker := time.NewTicker(e.lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				err := e.store.Heartbeat(ctx, task.ProjectID, task.ID, task.LeaseToken, e.lease)
				if errors.Is(err, model.ErrLeaseLost) {
					lost.Store(true)
					cancel()
					return
				}
				e.report("renew lease of "+task.ID, err)
			}
		}
	}()
	return runCtx, func() bool {
		close(done)
		<-finished
		cancel()
		return lost.Load()
	}
}

// attempt answers run_if and runs the step, evaluating both in one job.
func (e *Engine) attempt(ctx context.Context, claim model.Claim, def *spec.Definition, snap model.Snapshot, secrets map[string]string) (outcome, error) {
	t, known := tasksByKey(def)[claim.Task.Key]
	if !known {
		return failed("the task is not in the workflow"), nil
	}
	woken := claim.PriorReason == model.ReasonSleeping
	current, ok := e.steps[t.Type]
	if t.Type == spec.TypeFunctionCall && e.functions != nil {
		current, ok = step{item: argsItem}, true
	}
	if !ok && t.Type != spec.TypeSleep {
		return failed(fmt.Sprintf("step type %q is not available", t.Type)), nil
	}
	var job tmpl.Job
	// The condition was answered before the wait; it is not asked twice.
	gated := t.RunIf != "" && !woken
	if gated {
		job.Items = append(job.Items, tmpl.Item{Kind: tmpl.KindCondition, Source: t.RunIf, Gate: true})
	}
	if ok {
		job.Items = append(job.Items, current.item(t))
	}
	reply, done, err := e.evaluate(ctx, t, snap, secrets, job)
	if done != nil || err != nil {
		return deref(done), err
	}
	switch {
	case reply.Error != "" && gated && reply.Failed == 0:
		return failed("run_if: " + reply.Error), nil
	case reply.Error != "":
		return failed(reply.Error), nil
	case reply.Stopped:
		return outcome{state: plan.Skipped, reason: plan.ReasonRunIfFalse}, nil
	case t.Type == spec.TypeSleep:
		return e.sleep(claim.Task, t, woken), nil
	}
	if len(reply.Values) != len(job.Items) {
		return outcome{}, errors.New("the evaluator answered too few values")
	}
	value := reply.Values[len(reply.Values)-1]
	if current.read == nil {
		return e.call(ctx, claim.Task, t, value), nil
	}
	result, err := current.read(t, value)
	if err != nil {
		return outcome{state: plan.Failed, err: err.Error(), log: result.log}, nil
	}
	return success(result), nil
}

func failed(why string) outcome { return outcome{state: plan.Failed, err: why} }

func deref(o *outcome) outcome {
	if o == nil {
		return outcome{}
	}
	return *o
}

// evaluate runs the job within the task's timeout. A job the task is to blame
// for comes back as its outcome; an error means the platform could not run it.
func (e *Engine) evaluate(ctx context.Context, t spec.Task, snap model.Snapshot, secrets map[string]string,
	job tmpl.Job,
) (tmpl.Reply, *outcome, error) {
	if len(job.Items) == 0 {
		return tmpl.Reply{}, nil, nil // a wait with no condition: nothing to start a child for
	}
	var err error
	if job.Scope, err = scopeOf(snap, secrets); err != nil {
		out := failed(err.Error())
		return tmpl.Reply{}, &out, nil
	}
	// The sandbox starts the task's time when its child starts, not while the
	// task waits for a turn behind other projects.
	job.Project, job.Timeout = snap.Execution.ProjectID, time.Duration(t.TimeoutSeconds)*time.Second
	reply, err := e.evaluator.Run(ctx, job)
	var out outcome
	switch {
	case err == nil:
		return reply, nil, nil
	case errors.Is(err, tmpl.ErrTimedOut):
		out = timedOut(t.TimeoutSeconds)
	case errors.Is(err, tmpl.ErrTooSlow), errors.Is(err, tmpl.ErrTooCostly), errors.Is(err, tmpl.ErrTooLarge),
		errors.Is(err, tmpl.ErrBadJob):
		out = failed(err.Error())
	default:
		return reply, nil, err
	}
	return reply, &out, nil
}

// sleep waits in the queue, so it holds no slot and survives a restart. A wait
// longer than the task's timeout ends at the timeout.
func (e *Engine) sleep(run model.TaskRun, t spec.Task, woken bool) outcome {
	seconds, _ := t.Props["seconds"].(float64)
	limit := float64(run.TimeoutSeconds)
	if woken {
		if limit > 0 && seconds > limit {
			return timedOut(run.TimeoutSeconds)
		}
		return outcome{state: plan.Success}
	}
	if limit > 0 {
		seconds = math.Min(seconds, limit)
	}
	at := e.now().Add(time.Duration(seconds) * time.Second)
	return outcome{state: plan.Queued, reason: model.ReasonSleeping, availableAt: &at}
}

func timedOut(seconds int) outcome {
	return outcome{state: plan.TimedOut, err: fmt.Sprintf("the task ran past its timeout of %s", time.Duration(seconds)*time.Second)}
}

func success(result stepResult) outcome {
	out := outcome{state: plan.Success, log: result.log}
	if result.outputs == nil {
		return out
	}
	encoded, err := json.Marshal(result.outputs)
	if err != nil {
		return outcome{state: plan.Failed, err: "the outputs cannot be stored: " + err.Error()}
	}
	out.outputs = encoded
	return out
}

// mask hides the project's secrets in everything about to be stored.
func mask(o outcome, m *tmpl.Masker) outcome {
	if m == nil {
		return o
	}
	o.err, o.log = m.Mask(o.err), m.Mask(o.log)
	if o.outputs == nil {
		return o
	}
	var decoded any
	err := unmarshal(o.outputs, &decoded)
	if err == nil {
		decoded, err = m.Value(decoded)
	}
	if err == nil {
		o.outputs, err = json.Marshal(decoded)
	}
	if err != nil {
		return outcome{state: plan.Failed, err: m.Mask("the outputs cannot be stored: " + err.Error()), log: o.log}
	}
	return o
}

// bound keeps one attempt's text within the columns it goes to.
func bound(o outcome) outcome {
	if len(o.outputs) > maxOutputBytes {
		o = outcome{state: plan.Failed, err: fmt.Sprintf("the outputs are larger than %d KiB", maxOutputBytes>>10), log: o.log}
	}
	o.log, o.err = truncate(o.log, maxLogBytes), truncate(o.err, maxErrorBytes)
	return o
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "")
}

// complete records an attempt and whatever follows from it, under the run's lock.
func (e *Engine) complete(ctx context.Context, claim model.Claim, def *spec.Definition, o outcome, m *tmpl.Masker) error {
	// Masked before it is cut, or a cut could leave part of a secret.
	o = bound(mask(o, m))
	var ref model.ExecutionRef
	err := e.change(ctx, claim, func(snap model.Snapshot, run model.TaskRun) (model.Changes, error) {
		killing := snap.Execution.State == model.ExecutionKilling
		change := e.taskChange(def, run, o, killing)
		ch := model.Changes{Actor: actorSystem, Tasks: []model.TaskChange{change}}
		if change.State != model.TaskState(plan.Queued) {
			decide(def, snap, &ch, killing)
		}
		if ch.ExecutionState.Terminal() {
			ref = model.ExecutionRef{ProjectID: snap.Execution.ProjectID, WorkflowID: snap.Execution.WorkflowID, ID: snap.Execution.ID}
		}
		return ch, nil
	})
	if errors.Is(err, errStale) {
		e.log.Info("workflow: result dropped, the task moved on", "task", claim.Task.ID)
		return nil
	}
	if err == nil && ref.ID != "" {
		e.report("start queued runs", e.promote(ctx, ref))
	}
	return err
}

// taskChange applies the retry rule to how an attempt ended.
func (e *Engine) taskChange(def *spec.Definition, run model.TaskRun, o outcome, killing bool) model.TaskChange {
	change := model.TaskChange{ID: run.ID, State: model.TaskState(o.state), Reason: o.reason, Error: o.err,
		Outputs: o.outputs, AttemptError: o.err, LogTail: o.log, AttemptState: string(o.state)}
	switch {
	case killing:
		change.State, change.Reason, change.AttemptState = model.TaskState(plan.Killed), "", string(plan.Killed)
		change.Outputs = nil
	case o.state == plan.Queued:
		change.AvailableAt, change.RefundAttempt, change.AttemptState = o.availableAt, true, ""
	case o.state == plan.Skipped:
		change.AttemptState = string(plan.Success)
	case o.state == plan.Failed || o.state == plan.TimedOut:
		e.retryOrEnd(tasksByKey(def)[run.Key], run, &change, run.MaxAttempts)
	}
	return change
}

// retryOrEnd queues another try while there are tries left, and otherwise ends
// the task as its own failure or, when allowed to fail, as a warning.
func (e *Engine) retryOrEnd(t spec.Task, run model.TaskRun, change *model.TaskChange, maxAttempts int) {
	if run.Attempts < maxAttempts {
		at := e.now().Add(e.retryDelay(t.Retry, run.Attempts))
		change.State, change.AvailableAt = model.TaskState(plan.Queued), &at
		return
	}
	if run.AllowFailure {
		change.State = model.TaskState(plan.Warning)
	}
}

// retryDelay is the wait after the given number of failed tries.
func (e *Engine) retryDelay(r *spec.Retry, tries int) time.Duration {
	if r == nil {
		return 0
	}
	delay := time.Duration(r.DelayMs) * time.Millisecond
	ceiling := time.Duration(r.MaxDelayMs) * time.Millisecond
	if ceiling == 0 {
		ceiling = time.Hour
	}
	if r.Backoff == spec.BackoffExponential {
		for range min(tries-1, 32) {
			delay = min(delay*2, ceiling)
		}
	}
	delay = min(delay, ceiling)
	if r.Jitter {
		return e.jitter(delay)
	}
	return delay
}

// scopeOf is what the templates of a task can read.
func scopeOf(snap model.Snapshot, secrets map[string]string) (tmpl.Scope, error) {
	exec := snap.Execution
	scope := tmpl.Scope{
		Outputs: map[string]any{}, Tasks: map[string]any{}, Secrets: secrets,
		Execution: map[string]any{"id": exec.ID, "workflowId": exec.WorkflowID, "revision": exec.Revision},
	}
	if err := decodeObject(exec.Inputs, &scope.Inputs); err != nil {
		return scope, fmt.Errorf("the run's inputs cannot be read: %w", err)
	}
	if err := decodeObject(exec.TriggerPayload, &scope.Trigger); err != nil {
		return scope, fmt.Errorf("the run's trigger cannot be read: %w", err)
	}
	if scope.Trigger == nil {
		scope.Trigger = map[string]any{}
	}
	scope.Trigger["type"] = exec.TriggerKind
	tasks := slices.Clone(snap.Tasks)
	slices.SortStableFunc(tasks, func(a, b model.TaskRun) int { return endedAt(a).Compare(endedAt(b)) })
	for _, t := range tasks {
		if !plan.State(t.State).Terminal() {
			continue
		}
		scope.Tasks[t.Key] = map[string]any{"status": string(t.State), "error": t.Error}
		if out := outputsOf(t); out != nil {
			scope.Outputs[t.Key] = out
		}
		failed := plan.State(t.State) == plan.Failed || plan.State(t.State) == plan.TimedOut
		if failed && !t.ErrorHandler && scope.Execution["error"] == nil {
			scope.Execution["error"], scope.Execution["failedTask"] = t.Error, t.Key
		}
	}
	return scope, nil
}

func endedAt(t model.TaskRun) time.Time {
	if t.EndedAt == nil {
		return time.Time{}
	}
	return *t.EndedAt
}

func decodeObject(raw json.RawMessage, into *map[string]any) error {
	if len(raw) == 0 {
		return nil
	}
	return unmarshal(raw, into)
}

// unmarshal keeps numbers as they are written: a large id must not be rounded on
// its way from one task to the next.
func unmarshal(raw []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder.Decode(into)
}
