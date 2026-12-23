package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/plan"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

// Why a function was not called; the caller's other errors are the platform's.
var (
	ErrFunctionMissing = errors.New("the function is not deployed")
	ErrAnswerTooLarge  = errors.New("the function's answer is too large")
)

// CallRequest is one call of a project's deployed function.
type CallRequest struct {
	ProjectID, Function string
	// IdempotencyKey is the same for every attempt of one task of one run.
	IdempotencyKey string
	Args           json.RawMessage
}

// CallResult is what the function answered.
type CallResult struct {
	Status int
	Body   string
}

// FunctionCaller calls a deployed function in its project's runtime. It answers
// ErrNotServable for a project that may not be served.
type FunctionCaller interface {
	Call(ctx context.Context, r CallRequest) (CallResult, error)
}

// callTimeout is the runtime's own limit and a little more, for a task with none.
const callTimeout = 40 * time.Second

func argsItem(t spec.Task) tmpl.Item {
	args := t.Props["args"]
	if args == nil {
		args = map[string]any{}
	}
	return tmpl.Item{Kind: tmpl.KindValue, Source: args}
}

// call sends the rendered args to the function and reads its answer.
func (e *Engine) call(ctx context.Context, run model.TaskRun, t spec.Task, args any) outcome {
	encoded, err := json.Marshal(args)
	if err != nil {
		return failed("the args cannot be sent")
	}
	limit := callTimeout
	if t.TimeoutSeconds > 0 {
		limit = time.Duration(t.TimeoutSeconds) * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	name := prop(t, "function")
	result, err := e.functions.Call(ctx, CallRequest{ProjectID: run.ProjectID, Function: name, IdempotencyKey: run.ID, Args: encoded})
	if err != nil {
		return e.callFailure(ctx, run, name, limit, err)
	}
	if result.Status >= 400 {
		return outcome{state: plan.Failed, err: fmt.Sprintf("the function answered %d", result.Status), log: result.Body}
	}
	return success(stepResult{outputs: map[string]any{"status": result.Status, "body": answerBody(result.Body)}})
}

// callFailure stores a fixed sentence: the error itself can name internal hosts.
func (e *Engine) callFailure(ctx context.Context, run model.TaskRun, name string, limit time.Duration, err error) outcome {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return timedOut(int(limit / time.Second))
	case errors.Is(err, ErrFunctionMissing):
		return failed(fmt.Sprintf("the function %q is not deployed", name))
	case errors.Is(err, ErrNotServable):
		return failed("the project may not be served")
	case errors.Is(err, ErrAnswerTooLarge):
		return failed(fmt.Sprintf("the function's answer is larger than %d KiB", maxOutputBytes>>10))
	}
	e.log.Warn("workflow: function call failed", "task", run.ID, "err", err)
	return failed("the function could not be called")
}

// answerBody is the answer as a value when it is one JSON value, else its text.
func answerBody(body string) any {
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || decoder.InputOffset() != int64(len(strings.TrimRight(body, " \t\r\n"))) {
		return body
	}
	return value
}
