package engine

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

// stepResult is what a step that succeeded leaves behind.
type stepResult struct {
	outputs map[string]any
	log     string
}

// Evaluator renders a task's templates away from this process (tmpl.Sandbox).
type Evaluator interface {
	Run(ctx context.Context, job tmpl.Job) (tmpl.Reply, error)
}

// step is one step type that does no I/O, so running one twice does no harm:
// what to evaluate, and what the value means. Sleep is not here: it is a wait in
// the queue, not work.
type step struct {
	item func(t spec.Task) tmpl.Item
	read func(t spec.Task, value any) (stepResult, error)
}

// sideEffects reports a step that acts outside the run: a lost one is not
// repeated unless the task asked for retries.
func sideEffects(kind string) bool { return kind == spec.TypeFunctionCall }

const defaultFailMessage = "failed by a fail step"

func inProcessSteps() map[string]step {
	return map[string]step{
		spec.TypeLog:    {textOf("message"), logResult},
		spec.TypeSet:    {valuesItem, setResult},
		spec.TypeFail:   {textOf("message"), failResult},
		spec.TypeIf:     {conditionItem, ifResult},
		spec.TypeSwitch: {textOf("value"), switchResult},
	}
}

func prop(t spec.Task, name string) string {
	s, _ := t.Props[name].(string)
	return s
}

func textOf(name string) func(spec.Task) tmpl.Item {
	return func(t spec.Task) tmpl.Item { return tmpl.Item{Kind: tmpl.KindText, Source: prop(t, name)} }
}

func valuesItem(t spec.Task) tmpl.Item {
	return tmpl.Item{Kind: tmpl.KindValue, Source: t.Props["values"]}
}

func conditionItem(t spec.Task) tmpl.Item {
	return tmpl.Item{Kind: tmpl.KindCondition, Source: prop(t, "condition")}
}

func logResult(_ spec.Task, value any) (stepResult, error) {
	message, _ := value.(string)
	return stepResult{log: message}, nil
}

func setResult(_ spec.Task, value any) (stepResult, error) {
	out, ok := value.(map[string]any)
	if !ok {
		return stepResult{}, errors.New("values is not a mapping")
	}
	return stepResult{outputs: out}, nil
}

func failResult(_ spec.Task, value any) (stepResult, error) {
	message, _ := value.(string)
	if message == "" {
		message = defaultFailMessage
	}
	return stepResult{}, errors.New(message)
}

func ifResult(_ spec.Task, value any) (stepResult, error) {
	branch := spec.BranchFalse
	if value == true {
		branch = spec.BranchTrue
	}
	return stepResult{outputs: map[string]any{outputBranch: branch}}, nil
}

// switchResult takes the case named like the value, and the default when none is.
func switchResult(t spec.Task, value any) (stepResult, error) {
	name, _ := value.(string)
	if _, known := t.Branches[name]; !known {
		name = spec.BranchDefault
	}
	return stepResult{outputs: map[string]any{outputBranch: name}}, nil
}
