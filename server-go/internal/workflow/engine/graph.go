package engine

import (
	"cmp"
	"encoding/json"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/plan"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
)

// outputBranch is where an if or switch records the branch it took.
const outputBranch = "branch"

func definitionOf(rev model.Revision) (*spec.Definition, error) {
	var def spec.Definition
	if err := json.Unmarshal(rev.Compiled, &def); err != nil {
		return nil, fmt.Errorf("revision %d of workflow %s: %w", rev.Number, rev.WorkflowID, err)
	}
	return &def, nil
}

func tasksByKey(def *spec.Definition) map[string]spec.Task {
	out := make(map[string]spec.Task, len(def.Tasks)+len(def.Errors))
	for _, list := range [][]spec.Task{def.Tasks, def.Errors} {
		for _, t := range list {
			out[t.Key] = t
		}
	}
	return out
}

// nodesOf is the planner's view of the stored task runs.
func nodesOf(def *spec.Definition, tasks []model.TaskRun) []plan.Node {
	byKey := tasksByKey(def)
	nodes := make([]plan.Node, len(tasks))
	for i, run := range tasks {
		t := byKey[run.Key]
		nodes[i] = plan.Node{
			Key: run.Key, State: plan.State(run.State), Reason: run.Reason,
			DependsOn: t.DependsOn, ErrorHandler: run.ErrorHandler, Branches: t.Branches,
		}
		if len(t.Branches) > 0 {
			nodes[i].Taken, _ = outputsOf(run)[outputBranch].(string)
		}
	}
	return nodes
}

func outputsOf(run model.TaskRun) map[string]any {
	var out map[string]any
	if len(run.Outputs) > 0 && json.Unmarshal(run.Outputs, &out) != nil {
		return nil
	}
	return out
}

// decide turns the planner's answer for tasks, after the changes already in
// ch, into further changes. A killing run is only wound down.
func decide(def *spec.Definition, snap model.Snapshot, ch *model.Changes, killing bool) {
	tasks := apply(snap.Tasks, ch.Tasks)
	nodes := nodesOf(def, tasks)
	var d plan.Decision
	if killing {
		d = plan.Kill(nodes)
	} else {
		d = plan.Advance(nodes)
	}
	ids := make(map[string]string, len(tasks))
	for _, t := range tasks {
		ids[t.Key] = t.ID
	}
	for _, tr := range d.Transitions {
		ch.Tasks = append(ch.Tasks, model.TaskChange{ID: ids[tr.Key], State: model.TaskState(tr.State), Reason: tr.Reason})
	}
	if !d.Done {
		return
	}
	ch.ExecutionState = model.ExecutionState(d.Outcome)
	if d.Outcome == plan.FailedRun && ch.ExecutionError == "" {
		ch.ExecutionError = firstFailure(apply(tasks, ch.Tasks), ch.Tasks)
	}
}

// firstFailure says which task failed the run and why.
func firstFailure(tasks []model.TaskRun, changes []model.TaskChange) string {
	errorsByID := map[string]string{}
	for _, c := range changes {
		errorsByID[c.ID] = c.Error
	}
	for _, t := range tasks {
		state := plan.State(t.State)
		if state == plan.Failed || state == plan.TimedOut {
			return fmt.Sprintf("task %s: %s", t.Key, cmp.Or(errorsByID[t.ID], t.Error))
		}
	}
	return ""
}

// apply returns tasks as they will be once changes are written.
func apply(tasks []model.TaskRun, changes []model.TaskChange) []model.TaskRun {
	out := make([]model.TaskRun, len(tasks))
	copy(out, tasks)
	index := make(map[string]int, len(out))
	for i, t := range out {
		index[t.ID] = i
	}
	for _, c := range changes {
		if i, ok := index[c.ID]; ok {
			out[i].State, out[i].Reason = c.State, c.Reason
			if c.Outputs != nil {
				out[i].Outputs = c.Outputs
			}
		}
	}
	return out
}
