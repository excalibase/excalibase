package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

type functions struct {
	mu     sync.Mutex
	calls  []CallRequest
	answer func(ctx context.Context, n int) (CallResult, error)
}

func (f *functions) Call(ctx context.Context, r CallRequest) (CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, r)
	n := len(f.calls)
	f.mu.Unlock()
	return f.answer(ctx, n)
}

func answers(status int, body string) *functions {
	return &functions{answer: func(context.Context, int) (CallResult, error) { return CallResult{Status: status, Body: body}, nil }}
}

func callRig(t *testing.T, f *functions, tasks string) (*rig, string) {
	t.Helper()
	r := newRig(t, flow(tasks))
	r.engine.functions = f
	return r, r.start(nil).ID
}

const oneCall = "  - {id: a, type: function.call, function: jobs, args: {n: 1000000, key: \"{{ secret('TOKEN') }}\"}}\n"

func TestFunctionCall_SendsArgsAndKeepsTheAnswer(t *testing.T) {
	f := answers(200, `{"id": 9007199254740993, "ok": true}`)
	r, id := callRig(t, f, oneCall+"  - {id: b, type: set, depends_on: a, values: {ok: \"{{ outputs.a.body.ok }}\", s: \"{{ outputs.a.status }}\"}}\n")
	r.settle()
	r.expect(id, model.ExecutionSuccess, "a=SUCCESS b=SUCCESS")
	sent := f.calls[0]
	want := `{"key":"` + fakeValue + `","n":1000000}`
	if sent.ProjectID != project || sent.Function != "jobs" || string(sent.Args) != want || sent.IdempotencyKey != r.task(id, "a").ID {
		t.Errorf("%+v %s", sent, sent.Args)
	}
	if got := string(r.task(id, "a").Outputs); got != `{"body":{"id":9007199254740993,"ok":true},"status":200}` {
		t.Errorf("outputs %s", got)
	}
	if got := string(r.task(id, "b").Outputs); got != `{"ok":true,"s":200}` {
		t.Errorf("b %s", got)
	}
}

func TestFunctionCall_ATextAnswerIsKeptAsText(t *testing.T) {
	r, id := callRig(t, answers(200, "done: "+fakeValue), oneCall)
	r.settle()
	if got := string(r.task(id, "a").Outputs); got != `{"body":"done: ***","status":200}` {
		t.Errorf("outputs %s", got)
	}
}

func TestFunctionCall_RetriesWithOneIdempotencyKey(t *testing.T) {
	f := answers(503, "busy "+fakeValue)
	r, id := callRig(t, f, "  - {id: a, type: function.call, function: jobs, retry: {max_attempts: 2}}\n")
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=FAILED")
	if len(f.calls) != 2 || f.calls[0].IdempotencyKey != f.calls[1].IdempotencyKey || string(f.calls[0].Args) != "{}" {
		t.Fatalf("%+v", f.calls)
	}
	a := r.task(id, "a")
	if a.Error != "the function answered 503" || r.store.attempts[a.ID][0].LogTail != "busy ***" {
		t.Errorf("%q %q", a.Error, r.store.attempts[a.ID][0].LogTail)
	}
}

func TestFunctionCall_Failures(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"missing":      {ErrFunctionMissing, `the function "jobs" is not deployed`},
		"not servable": {ErrNotServable, "the project may not be served"},
		"too large":    {ErrAnswerTooLarge, "the function's answer is larger than 256 KiB"},
		// What went wrong inside the platform is logged, not stored.
		"other": {errors.New("dial tcp runtime.internal:8000: refused"), "the function could not be called"},
	} {
		f := &functions{answer: func(context.Context, int) (CallResult, error) { return CallResult{}, c.err }}
		r, id := callRig(t, f, oneCall)
		r.settle()
		if got := r.task(id, "a"); got.State != "FAILED" || got.Error != c.want {
			t.Errorf("%s: %s %q", name, got.State, got.Error)
		}
		if strings.Contains(r.store.dump(), "runtime.internal") {
			t.Errorf("%s: internal address stored", name)
		}
	}
}

func TestFunctionCall_TimesOut(t *testing.T) {
	f := &functions{answer: func(ctx context.Context, _ int) (CallResult, error) {
		<-ctx.Done()
		return CallResult{}, ctx.Err()
	}}
	r, id := callRig(t, f, "  - {id: a, type: function.call, function: jobs, timeout: 1s}\n")
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=TIMED_OUT")
}

// A call may have happened: a lost replica's call is not repeated unless the
// task asked for retries.
func TestFunctionCall_ALostCallIsNotRepeatedByItself(t *testing.T) {
	f := answers(200, "")
	r, id := callRig(t, f, "  - {id: a, type: function.call, function: jobs}\n")
	r.claim()
	r.clock.advance(2 * time.Minute)
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=FAILED")
	if len(f.calls) != 0 {
		t.Error("called again")
	}
}

func TestFunctionCall_WithoutACallerFails(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: function.call, function: jobs}\n"))
	id := r.start(nil).ID
	r.settle()
	if got := r.task(id, "a").Error; got != `step type "function.call" is not available` {
		t.Errorf("%q", got)
	}
}

func TestAnswerBody(t *testing.T) {
	for body, isText := range map[string]bool{`{"a":1} and more`: true, `1 2`: true, "": true, "{\"a\":1}\n": false, `[1]`: false} {
		if _, got := answerBody(body).(string); got != isText {
			t.Errorf("%q: text=%v", body, got)
		}
	}
}
