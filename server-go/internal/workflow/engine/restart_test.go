package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

const fixable = `id: f
tasks:
  - {id: ok, type: set, values: {v: 1}}
  - {id: call, type: function.call, function: jobs, depends_on: ok, retry: {max_attempts: 2}}
  - {id: after, type: set, depends_on: call, values: {v: "{{ outputs.ok.v }}{{ outputs.call.status }}"}}
errors:
  - {id: h, type: log, message: "{{ execution.failedTask }}"}
`

func restartRig(t *testing.T, source string) (*rig, *functions, string) {
	t.Helper()
	f := answers(500, "")
	r := newRig(t, source)
	r.engine.functions = f
	id := r.start(nil).ID
	r.settle()
	return r, f, id
}

func (r *rig) restart(id string) error {
	return r.engine.Restart(context.Background(), project, id, "user-2")
}

func TestRestart_RunsOnlyWhatFailedAndKeepsCounting(t *testing.T) {
	r, f, id := restartRig(t, fixable)
	r.expect(id, model.ExecutionFailed, "ok=SUCCESS call=FAILED after=SKIPPED(upstream_failed) h=SUCCESS")
	// Still broken: the budget refills, and ends again.
	if err := r.restart(id); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := r.task(id, "call").Attempts; got != 4 || r.state(id) != model.ExecutionFailed {
		t.Fatalf("%d attempts, %s", got, r.state(id))
	}
	f.answer = func(context.Context, int) (CallResult, error) { return CallResult{Status: 200}, nil }
	if err := r.restart(id); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.expect(id, model.ExecutionSuccess, "ok=SUCCESS call=SUCCESS after=SUCCESS h=SKIPPED(not_needed)")
	if ok := r.task(id, "ok"); ok.Attempts != 1 {
		t.Errorf("a task that had succeeded ran %d times", ok.Attempts)
	}
	if got := r.task(id, "call").Attempts; got != 5 {
		t.Errorf("attempts %d", got)
	}
}

func TestRestart_AKilledRunWithAFreshDeadline(t *testing.T) {
	r := newRig(t, flow("  - {id: nap, type: sleep, duration: 1m}\n", "timeout: 10m\n"))
	id := r.start(nil).ID
	r.settle()
	r.clock.advance(11 * time.Minute)
	r.settle()
	if r.state(id) != model.ExecutionKilled {
		t.Fatal(r.state(id))
	}
	if err := r.restart(id); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.clock.advance(time.Minute)
	r.settle()
	r.expect(id, model.ExecutionSuccess, "nap=SUCCESS")
}

func TestRestart_Refusals(t *testing.T) {
	r, _, id := restartRig(t, flow("  - {id: a, type: fail}\n", "max_concurrent: 1\n"))
	other := r.start(nil).ID
	if err := r.restart(other); !errors.Is(err, model.ErrNotRestartable) {
		t.Errorf("a running one: %v", err)
	}
	// The other run holds the only slot.
	if err := r.restart(id); !errors.Is(err, model.ErrConcurrencyLimit) {
		t.Errorf("at the limit: %v", err)
	}
	r.settle()
	r.gate.running = false
	if err := r.restart(id); !errors.Is(err, ErrNotServable) {
		t.Errorf("suspended: %v", err)
	}
	r.gate.running = true
	for range model.MaxRestarts {
		if err := r.restart(id); err != nil {
			t.Fatal(err)
		}
		r.settle()
	}
	if err := r.restart(id); !errors.Is(err, model.ErrRestartLimit) {
		t.Errorf("limit: %v", err)
	}
}
