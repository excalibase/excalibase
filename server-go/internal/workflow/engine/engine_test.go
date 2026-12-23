package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

var sandboxPath string

func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "wfeval")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		sandboxPath = filepath.Join(dir, "excalibase-wfeval")
		build := exec.Command("go", "build", "-o", sandboxPath, "github.com/excalibase/provisioning-poc/cmd/wfeval")
		if out, err := build.CombinedOutput(); err != nil {
			panic(string(out))
		}
		return m.Run()
	}())
}

func sandbox() *tmpl.Sandbox { return tmpl.NewSandbox(tmpl.Options{Path: sandboxPath}) }

// evaluatorFunc stands in for the sandbox.
type evaluatorFunc func(context.Context, tmpl.Job) (tmpl.Reply, error)

func (f evaluatorFunc) Run(ctx context.Context, job tmpl.Job) (tmpl.Reply, error) { return f(ctx, job) }

// fakeValue stands for a secret; built here so no scanner takes it for one.
var fakeValue = "v-" + strings.Repeat("7", 12)

const (
	project  = "proj-one"
	workflow = "wf_one"
)

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

type secrets struct {
	values map[string]string
	err    error
}

func (s *secrets) GetAll(string) (map[string]string, error) { return s.values, s.err }

type gate struct {
	running bool
	err     error
}

func (g *gate) CheckRunning(context.Context, string) (bool, error) { return g.running, g.err }

type rig struct {
	t       *testing.T
	clock   *clock
	store   *fakeStore
	secrets *secrets
	gate    *gate
	engine  *Engine
}

func newRig(t *testing.T, source string) *rig {
	t.Helper()
	r := &rig{t: t, clock: &clock{at: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)}, gate: &gate{running: true},
		secrets: &secrets{values: map[string]string{"TOKEN": fakeValue}}}
	r.store = newFakeStore(r.clock.now)
	r.engine = r.newEngine()
	r.save(source)
	return r
}

func (r *rig) newEngine() *Engine {
	r.t.Helper()
	e, err := New(Config{Store: r.store, Secrets: r.secrets, Gate: r.gate, Now: r.clock.now, Evaluator: sandbox()})
	if err != nil {
		r.t.Fatal(err)
	}
	return e
}

func (r *rig) save(source string) {
	r.t.Helper()
	def, err := Validate([]byte(source))
	if err != nil {
		r.t.Fatalf("validate: %v", err)
	}
	compiled, err := json.Marshal(def)
	if err != nil {
		r.t.Fatal(err)
	}
	r.store.save(project, workflow, compiled)
}

func (r *rig) start(inputs map[string]any) model.Execution {
	r.t.Helper()
	exec, created, err := r.engine.Start(context.Background(), StartRequest{ProjectID: project, WorkflowID: workflow,
		TriggerKind: "manual", Inputs: inputs, StartedBy: "user-1"})
	if err != nil || !created {
		r.t.Fatalf("start: %v %v", created, err)
	}
	r.clock.advance(time.Millisecond)
	return exec
}

// settle ticks until a tick changes nothing.
func (r *rig) settle() {
	r.t.Helper()
	for range 100 {
		before := len(r.store.history)
		r.engine.Tick(context.Background())
		r.engine.Wait()
		if len(r.store.history) == before {
			return
		}
	}
	r.t.Fatal("the run never settled")
}

func (r *rig) state(id string) model.ExecutionState { return r.store.execs[id].State }

func (r *rig) task(id, key string) model.TaskRun {
	r.t.Helper()
	for _, t := range r.store.tasks[id] {
		if t.Key == key {
			return t
		}
	}
	r.t.Fatalf("no task %s", key)
	return model.TaskRun{}
}

// states renders "key=STATE(reason)" for every task in workflow order.
func (r *rig) states(id string) string {
	var parts []string
	for _, t := range r.store.tasks[id] {
		s := t.Key + "=" + string(t.State)
		if t.Reason != "" {
			s += "(" + t.Reason + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " ")
}

func (r *rig) expect(id string, state model.ExecutionState, tasks string) {
	r.t.Helper()
	if got := r.state(id); got != state {
		r.t.Errorf("run is %s, want %s (%s)", got, state, r.states(id))
	}
	if got := r.states(id); got != tasks {
		r.t.Errorf("tasks\n got  %s\n want %s", got, tasks)
	}
}

func flow(tasks string, extra ...string) string {
	return "id: f\ntasks:\n" + tasks + strings.Join(extra, "")
}

const branching = `id: f
inputs:
  - {id: kind, type: STRING, default: big}
tasks:
  - {id: a, type: set, values: {n: 4, who: "{{ inputs.kind }}"}}
  - {id: check, type: if, depends_on: a, condition: "{{ outputs.a.n > 3 }}", then: [yes], else: [no]}
  - {id: yes, type: log, depends_on: check, message: "got {{ outputs.a.who }}"}
  - {id: no, type: log, depends_on: check, message: never}
  - {id: pick, type: switch, depends_on: [yes, no], value: "{{ inputs.kind }}", cases: {big: [large]}, default: [other]}
  - {id: large, type: log, depends_on: pick, message: large}
  - {id: other, type: log, depends_on: pick, message: other}
`

func TestRun_BranchesAndPassesOutputsOn(t *testing.T) {
	r := newRig(t, branching)
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionSuccess,
		"a=SUCCESS check=SUCCESS yes=SUCCESS no=SKIPPED(branch_not_taken) pick=SUCCESS large=SUCCESS other=SKIPPED(branch_not_taken)")
	yes := r.task(id, "yes")
	if log := r.store.attempts[yes.ID][0].LogTail; log != "got big" {
		t.Errorf("log %q", log)
	}
}

// A switch value that matches no case takes the default branch.
func TestRun_SwitchDefault(t *testing.T) {
	r := newRig(t, branching)
	for _, value := range []string{"small", "default"} {
		id := r.start(map[string]any{"kind": value}).ID
		r.settle()
		if got := r.states(id); !strings.Contains(got, "large=SKIPPED(branch_not_taken) other=SUCCESS") {
			t.Errorf("%s: %s", value, got)
		}
	}
}

func TestRun_AFailureSkipsDependentsAndRunsTheHandler(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: fail, message: "boom {{ 1 + 1 }}"}
  - {id: b, type: log, message: x, depends_on: a}
errors:
  - {id: h, type: set, values: {why: "{{ execution.failedTask }}: {{ execution.error }}"}}
`))
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=FAILED b=SKIPPED(upstream_failed) h=SUCCESS")
	if got := string(r.task(id, "h").Outputs); got != `{"why":"a: boom 2"}` {
		t.Errorf("handler saw %s", got)
	}
	if got := r.store.execs[id].ErrorSummary; got != "task a: boom 2" {
		t.Errorf("summary %q", got)
	}
}

func TestRun_AllowedFailureWarns(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: fail, allow_failure: true}
  - {id: b, type: log, message: "{{ tasks.a.status }} {{ tasks.a.error }}", depends_on: a}
`))
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionWarning, "a=WARNING b=SUCCESS")
	if log := r.store.attempts[r.task(id, "b").ID][0].LogTail; log != "WARNING failed by a fail step" {
		t.Errorf("log %q", log)
	}
}

func TestRun_RunIf(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: log, message: x, run_if: "{{ 1 > 2 }}"}
`))
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionWarning, "a=SKIPPED(run_if_false)") // nothing ran
}

func TestRun_RetriesStopAtMaxAttemptsAndKeepTheDelay(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: fail, retry: {max_attempts: 3, delay: 10s, backoff: exponential}}
`))
	id := r.start(nil).ID
	for step, wait := range []time.Duration{0, 10 * time.Second, 20 * time.Second} {
		if step > 0 {
			r.clock.advance(wait - time.Second)
			r.settle()
			if got := r.task(id, "a").Attempts; got != step {
				t.Fatalf("tried before its delay: %d attempts at step %d", got, step)
			}
			r.clock.advance(time.Second)
		}
		// A replica that starts now carries on from the stored count.
		r.engine = r.newEngine()
		r.settle()
		if got := r.task(id, "a").Attempts; got != step+1 {
			t.Fatalf("step %d: %d attempts", step, got)
		}
	}
	r.expect(id, model.ExecutionFailed, "a=FAILED")
}

func TestRetryDelay(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	constant := &spec.Retry{DelayMs: 5000, Backoff: spec.BackoffConstant}
	doubling := &spec.Retry{DelayMs: 5000, Backoff: spec.BackoffExponential, MaxDelayMs: 15000}
	for name, c := range map[string]struct {
		retry *spec.Retry
		tries int
		want  time.Duration
	}{
		"none": {nil, 1, 0}, "constant": {constant, 4, 5 * time.Second}, "first": {doubling, 1, 5 * time.Second},
		"second": {doubling, 2, 10 * time.Second}, "capped": {doubling, 40, 15 * time.Second},
	} {
		if got := r.engine.retryDelay(c.retry, c.tries); got != c.want {
			t.Errorf("%s: %v want %v", name, got, c.want)
		}
	}
	jittered := &spec.Retry{DelayMs: 5000, Backoff: spec.BackoffConstant, Jitter: true}
	for range 50 {
		if got := r.engine.retryDelay(jittered, 1); got < 2500*time.Millisecond || got > 5*time.Second {
			t.Fatalf("jitter %v", got)
		}
	}
}

func TestRun_AStepPastItsTimeoutEndsTimedOut(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x, timeout: 1s, retry: {max_attempts: 2}}\n"))
	r.engine.evaluator = evaluatorFunc(func(_ context.Context, job tmpl.Job) (tmpl.Reply, error) {
		if job.Timeout != time.Second || job.Project != project {
			t.Errorf("job of %q with %v", job.Project, job.Timeout)
		}
		return tmpl.Reply{}, tmpl.ErrTimedOut
	})
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=TIMED_OUT")
	a := r.task(id, "a")
	if tries := r.store.attempts[a.ID]; len(tries) != 2 || tries[0].State != "TIMED_OUT" {
		t.Errorf("attempts %+v", tries)
	}
}

func TestRun_SleepWaitsInTheQueue(t *testing.T) {
	r := newRig(t, flow(`  - {id: nap, type: sleep, duration: 5m, run_if: "{{ true }}"}
  - {id: b, type: log, message: x, depends_on: nap}
`))
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionRunning, "nap=QUEUED(sleeping) b=WAITING")
	if a := r.task(id, "nap"); a.Attempts != 0 || r.engine.slots.InUse() != 0 {
		t.Errorf("a wait spent a try or holds a slot: %d %d", a.Attempts, r.engine.slots.InUse())
	}
	r.clock.advance(5 * time.Minute)
	r.settle()
	r.expect(id, model.ExecutionSuccess, "nap=SUCCESS b=SUCCESS")
}

func TestRun_SleepLongerThanItsTimeout(t *testing.T) {
	r := newRig(t, flow("  - {id: nap, type: sleep, duration: 1h, timeout: 1m}\n"))
	id := r.start(nil).ID
	r.settle()
	r.clock.advance(time.Minute)
	r.settle()
	r.expect(id, model.ExecutionFailed, "nap=TIMED_OUT")
}

const leaky = `id: f
inputs:
  - {id: note, type: STRING}
tasks:
  - {id: a, type: set, values: {t: "{{ secret('TOKEN') }}", both: "Bearer {{ secret('TOKEN') }}"}}
  - {id: b, type: log, depends_on: a, message: "token {{ secret('TOKEN') }} and {{ outputs.a.t }}"}
  - {id: c, type: fail, depends_on: b, message: "bad {{ secret('TOKEN') }}"}
errors:
  - {id: h, type: log, message: "{{ secret('TOKEN') }} {{ execution.error }}"}
`

func TestRun_SecretsAreStoredNowhere(t *testing.T) {
	r := newRig(t, leaky)
	id := r.start(nil).ID
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=SUCCESS b=SUCCESS c=FAILED h=SUCCESS")
	if dump := r.store.dump(); strings.Contains(dump, fakeValue[:8]) || !strings.Contains(dump, "***") {
		t.Errorf("secret stored: %s", dump)
	}
}

func TestRun_UnknownSecretFailsTheTask(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: log, message: "{{ secret('NOPE') }}"}
`))
	id := r.start(nil).ID
	r.settle()
	if got := r.task(id, "a").Error; got != `secret "NOPE" is not set` {
		t.Errorf("error %q", got)
	}
}

func TestRun_OutputsAreBounded(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: set, values: {x: "{{ inputs.big }}", y: "{{ inputs.big }}", z: "{{ inputs.big }}", w: "{{ inputs.big }}", v: "{{ inputs.big }}"}}
`, "inputs:\n  - {id: big, type: STRING}\n"))
	id := r.start(map[string]any{"big": strings.Repeat("x", 60<<10)}).ID
	r.settle()
	if got := r.task(id, "a"); got.State != "FAILED" || !strings.Contains(got.Error, "larger than") || got.Outputs != nil {
		t.Errorf("%s %s %d", got.State, got.Error, len(got.Outputs))
	}
}

// What the platform cannot answer now never fails or kills a run.
func TestRun_HeldWhileThePlatformCannotTell(t *testing.T) {
	cases := map[string]func(r *rig){
		"gate error":    func(r *rig) { r.gate.err = errors.New("db down") },
		"suspended":     func(r *rig) { r.gate.running = false },
		"vault is down": func(r *rig) { r.secrets.err = errors.New("vault down") },
	}
	for name, break_ := range cases {
		r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
		id := r.start(nil).ID
		break_(r)
		r.settle()
		if got := r.task(id, "a"); got.State != "QUEUED" || got.Attempts != 0 || !got.AvailableAt.After(r.clock.now()) {
			t.Errorf("%s: %s %d", name, got.State, got.Attempts)
		}
		r.gate.running, r.gate.err, r.secrets.err = true, nil, nil
		r.clock.advance(holdDelay)
		r.settle()
		r.expect(id, model.ExecutionSuccess, "a=SUCCESS")
	}
}

// claim takes the tasks a replica would run, without running them.
func (r *rig) claim() []model.Claim {
	r.t.Helper()
	claims, err := r.store.ClaimTasks(context.Background(), model.ClaimRequest{Now: r.clock.now(), Limit: 10, PerProject: 10, Lease: time.Minute})
	if err != nil {
		r.t.Fatal(err)
	}
	return claims
}

func TestReap_ADeadReplicasTaskRunsAgainAndItsLateResultIsDropped(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: set, values: {v: 1}}\n"))
	id := r.start(nil).ID
	dead := r.claim()
	r.settle()
	r.expect(id, model.ExecutionRunning, "a=RUNNING") // the lease still holds
	r.clock.advance(2 * time.Minute)
	r.engine.Tick(context.Background())
	r.engine.Wait()
	r.settle()
	r.expect(id, model.ExecutionSuccess, "a=SUCCESS")
	if tries := r.store.attempts[r.task(id, "a").ID]; len(tries) != 2 || tries[0].State != attemptLost {
		t.Fatalf("attempts %+v", tries)
	}
	before := r.store.dump()
	if err := r.engine.runClaim(context.Background(), dead[0]); err != nil {
		t.Fatal(err)
	}
	if r.store.dump() != before {
		t.Error("the late result changed the run")
	}
}

func TestReap_ATaskThatKeepsLosingItsReplicaEnds(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	id := r.start(nil).ID
	for range lostTries {
		if len(r.claim()) != 1 {
			t.Fatal("not queued again")
		}
		r.clock.advance(2 * time.Minute)
		if err := r.engine.reap(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	r.expect(id, model.ExecutionFailed, "a=FAILED")
}

func TestRun_TwoReplicasRunEachTaskOnce(t *testing.T) {
	var tasks strings.Builder
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		tasks.WriteString("  - {id: " + k + ", type: log, message: x}\n")
	}
	tasks.WriteString("  - {id: join, type: log, message: x, depends_on: [a, b, c, d, e, f, g, h]}\n")
	r := newRig(t, flow(tasks.String()))
	id := r.start(nil).ID
	other := r.newEngine()
	for range 10 {
		var wg sync.WaitGroup
		for _, e := range []*Engine{r.engine, other} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				e.Tick(context.Background())
				e.Wait()
			}()
		}
		wg.Wait()
	}
	if r.state(id) != model.ExecutionSuccess {
		t.Fatalf("%s", r.states(id))
	}
	for _, task := range r.store.tasks[id] {
		if n := len(r.store.attempts[task.ID]); n != 1 {
			t.Errorf("%s ran %d times", task.Key, n)
		}
	}
}

func queueFlow(strategy string) string {
	return flow("  - {id: nap, type: sleep, duration: 1m}\n", "max_concurrent: 1\nconcurrency_strategy: "+strategy+"\n")
}

func TestConcurrency_CancelRefusesTheNewRun(t *testing.T) {
	r := newRig(t, queueFlow("cancel"))
	r.start(nil)
	_, _, err := r.engine.Start(context.Background(), StartRequest{ProjectID: project, WorkflowID: workflow, TriggerKind: "manual"})
	if !errors.Is(err, model.ErrConcurrencyLimit) || len(r.store.execs) != 1 {
		t.Fatalf("%v, %d runs", err, len(r.store.execs))
	}
}

func TestConcurrency_QueueStartsInOrder(t *testing.T) {
	r := newRig(t, queueFlow("queue"))
	first, second, third := r.start(nil).ID, r.start(nil).ID, r.start(nil).ID
	r.settle()
	for i, id := range []string{first, second, third} {
		for _, later := range []string{second, third}[i:] {
			if r.state(later) != model.ExecutionQueued {
				t.Fatalf("run %d: a later one is %s", i, r.state(later))
			}
		}
		if r.state(id) != model.ExecutionRunning {
			t.Fatalf("run %d is %s", i, r.state(id))
		}
		r.clock.advance(time.Minute)
		r.settle()
		if r.state(id) != model.ExecutionSuccess {
			t.Fatalf("run %d ended %s", i, r.state(id))
		}
	}
}

func TestConcurrency_CancelRunningReplaces(t *testing.T) {
	r := newRig(t, queueFlow("cancel_running"))
	first := r.start(nil).ID
	r.settle()
	second := r.start(nil).ID
	r.expect(first, model.ExecutionKilled, "nap=KILLED(killed_before_start)")
	if r.state(second) != model.ExecutionRunning {
		t.Errorf("second %s", r.state(second))
	}
}

func TestStart_Refusals(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n", "inputs:\n  - {id: n, type: INT, required: true}\n"))
	ctx := context.Background()
	req := StartRequest{ProjectID: project, WorkflowID: workflow, TriggerKind: "manual", Inputs: map[string]any{"n": 1}}
	refuse := func(name string, change func(*StartRequest), want func(error) bool) {
		t.Helper()
		bad := req
		change(&bad)
		if _, created, err := r.engine.Start(ctx, bad); created || !want(err) {
			t.Errorf("%s: %v %v", name, created, err)
		}
		if len(r.store.execs) != 0 {
			t.Errorf("%s: a run was stored", name)
		}
	}
	is := func(target error) func(error) bool { return func(err error) bool { return errors.Is(err, target) } }
	refuse("bad input", func(s *StartRequest) { s.Inputs = map[string]any{"n": "x"} }, func(err error) bool {
		var ie *spec.InputError
		return errors.As(err, &ie)
	})
	refuse("another project", func(s *StartRequest) { s.ProjectID = "proj-two" }, is(model.ErrNotFound))
	refuse("huge payload", func(s *StartRequest) { s.TriggerPayload = map[string]any{"b": strings.Repeat("x", maxPayloadBytes)} }, is(ErrBadRequest))
	refuse("long key", func(s *StartRequest) { s.IdempotencyKey = strings.Repeat("k", maxKeyLength+1) }, is(ErrBadRequest))
	r.gate.running = false
	refuse("not servable", func(*StartRequest) {}, is(ErrNotServable))
	r.gate.running = true
	wf := r.store.workflows[workflow]
	wf.Enabled = false
	r.store.workflows[workflow] = wf
	refuse("disabled", func(*StartRequest) {}, is(ErrDisabled))
}

func TestStart_TheSameKeyIsTheSameRun(t *testing.T) {
	r := newRig(t, queueFlow("cancel"))
	req := StartRequest{ProjectID: project, WorkflowID: workflow, TriggerKind: "manual", IdempotencyKey: "k1"}
	first, created, err := r.engine.Start(context.Background(), req)
	again, createdAgain, errAgain := r.engine.Start(context.Background(), req)
	if err != nil || errAgain != nil || !created || createdAgain || first.ID != again.ID {
		t.Fatalf("%v %v %v %v", created, err, createdAgain, errAgain)
	}
}

func TestStart_TriggerPayloadIsNotAnInput(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: set, values: {d: \"{{ trigger.day }} {{ trigger.type }}\", i: \"{{ inputs.day }}\"}}\n"))
	exec, _, err := r.engine.Start(context.Background(), StartRequest{ProjectID: project, WorkflowID: workflow,
		TriggerKind: "webhook", TriggerPayload: map[string]any{"day": "mon"}})
	if err != nil {
		t.Fatal(err)
	}
	r.settle()
	if got := string(r.task(exec.ID, "a").Outputs); got != `{"d":"mon webhook","i":""}` {
		t.Errorf("%s", got)
	}
}

func TestKill_WaitingAndRunningTasks(t *testing.T) {
	r := newRig(t, flow(`  - {id: a, type: log, message: x}
  - {id: nap, type: sleep, duration: 1h}
  - {id: b, type: log, message: x, depends_on: [a, nap]}
`))
	id := r.start(nil).ID
	claims := r.claim()
	if len(claims) != 2 {
		t.Fatal(len(claims))
	}
	if err := r.engine.runClaim(context.Background(), claims[1]); err != nil { // nap goes to sleep
		t.Fatal(err)
	}
	if err := r.engine.Kill(context.Background(), project, id, "user-1"); err != nil {
		t.Fatal(err)
	}
	r.expect(id, model.ExecutionKilling, "a=RUNNING nap=KILLED(killed_before_start) b=KILLED(killed_before_start)")
	if err := r.engine.runClaim(context.Background(), claims[0]); err != nil {
		t.Fatal(err)
	}
	r.expect(id, model.ExecutionKilled, "a=KILLED nap=KILLED(killed_before_start) b=KILLED(killed_before_start)")
	if err := r.engine.Kill(context.Background(), project, id, "user-1"); err != nil {
		t.Errorf("killing an ended run: %v", err)
	}
	if err := r.engine.Kill(context.Background(), "proj-two", id, "user-1"); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("another project: %v", err)
	}
}

func TestKill_ADeadReplicasTaskIsKilledByTheReaper(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	id := r.start(nil).ID
	r.claim()
	if err := r.engine.Kill(context.Background(), project, id, "user-1"); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(2 * time.Minute)
	r.settle()
	r.expect(id, model.ExecutionKilled, "a=KILLED")
}

func TestRun_ExecutionTimeoutKillsASleepingRun(t *testing.T) {
	r := newRig(t, flow("  - {id: nap, type: sleep, duration: 1h}\n", "timeout: 10m\n"))
	id := r.start(nil).ID
	r.settle()
	r.clock.advance(11 * time.Minute)
	r.settle()
	r.expect(id, model.ExecutionKilled, "nap=KILLED(killed_before_start)")
	if got := r.store.execs[id].ErrorSummary; got != overdueMsg {
		t.Errorf("summary %q", got)
	}
}

func TestRun_StopsAfterTheTaskInFlight(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	r.engine.poll = time.Millisecond
	started, release := make(chan struct{}), make(chan struct{})
	r.engine.evaluator = evaluatorFunc(func(context.Context, tmpl.Job) (tmpl.Reply, error) {
		close(started)
		<-release
		return tmpl.Reply{Values: []any{""}}, nil
	})
	id := r.start(nil).ID
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.engine.Run(ctx) }()
	<-started
	cancel()
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.expect(id, model.ExecutionSuccess, "a=SUCCESS")
}

func TestKeepLease_RenewsAndReportsALostLease(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	r.engine.lease = 3 * time.Millisecond
	r.start(nil)
	claim := r.claim()[0]
	ctx, stop := r.engine.keepLease(context.Background(), claim.Task)
	lost := claim.Task
	lost.LeaseToken = "someone else's"
	gone, stopGone := r.engine.keepLease(context.Background(), lost)
	select {
	case <-gone.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a lost lease did not stop the step")
	}
	if !stopGone() || ctx.Err() != nil || stop() {
		t.Error("lease state")
	}
}

func TestValidate_ChecksTemplates(t *testing.T) {
	src := flow(`  - {id: a, type: log, message: "{{ repeat('a', 9) }}", run_if: "inputs.x"}
  - {id: b, type: if, condition: "1 > 0", then: [c]}
  - {id: c, type: set, depends_on: b, values: {deep: [{x: "{{ nope }}"}]}}
`, "errors:\n  - {id: h, type: log, message: \"{{ \"}\n")
	var problems spec.Problems
	if _, err := Validate([]byte(src)); !errors.As(err, &problems) {
		t.Fatal(err)
	}
	var paths []string
	for _, p := range problems {
		paths = append(paths, p.Path)
	}
	want := "tasks[0].message tasks[0].run_if tasks[1].condition tasks[2].values errors[0].message"
	if got := strings.Join(paths, " "); got != want {
		t.Errorf("got %s", got)
	}
	if _, err := Validate([]byte("id: f")); err == nil {
		t.Error("shape not checked")
	}
	hook := flow("  - {id: a, type: log, message: x}\n", "triggers:\n  - {id: h, type: webhook}\n")
	if _, err := Validate([]byte(hook)); err == nil {
		t.Error("unrunnable trigger accepted")
	}
}

func TestNew_NeedsItsParts(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("made without a store")
	}
}

// What the sandbox cannot do at all is the platform's fault; what an expression
// costs is the task's.
func TestRun_EvaluatorFailures(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	id := r.start(nil).ID
	r.engine.evaluator = evaluatorFunc(func(context.Context, tmpl.Job) (tmpl.Reply, error) {
		return tmpl.Reply{}, tmpl.ErrSandboxUnavailable
	})
	r.settle()
	if got := r.task(id, "a"); got.State != "QUEUED" || got.Attempts != 0 {
		t.Fatalf("%s %d", got.State, got.Attempts)
	}
	r.engine.evaluator = evaluatorFunc(func(context.Context, tmpl.Job) (tmpl.Reply, error) {
		return tmpl.Reply{}, tmpl.ErrTooCostly
	})
	r.clock.advance(holdDelay)
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=FAILED")
	if got := r.task(id, "a").Error; got != tmpl.ErrTooCostly.Error() {
		t.Errorf("error %q", got)
	}
}

func TestRun_RunIfErrorIsNamed(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x, run_if: \"{{ secret('NOPE') }}\"}\n"))
	id := r.start(nil).ID
	r.settle()
	if got := r.task(id, "a").Error; got != `run_if: secret "NOPE" is not set` {
		t.Errorf("error %q", got)
	}
}

func TestKill_AClaimedTaskDoesNotRun(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	id := r.start(nil).ID
	claim := r.claim()[0]
	if err := r.engine.Kill(context.Background(), project, id, "user-1"); err != nil {
		t.Fatal(err)
	}
	r.engine.evaluator = evaluatorFunc(func(context.Context, tmpl.Job) (tmpl.Reply, error) {
		t.Error("a killed task was evaluated")
		return tmpl.Reply{}, nil
	})
	if err := r.engine.runClaim(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	r.expect(id, model.ExecutionKilled, "a=KILLED")
}

func TestRun_RunIfIsNotAskedAgainAfterAWait(t *testing.T) {
	r := newRig(t, flow("  - {id: nap, type: sleep, duration: 1m, run_if: \"{{ secret('TOKEN') startsWith 'v-' }}\"}\n"))
	id := r.start(nil).ID
	r.settle()
	r.secrets.values = map[string]string{"TOKEN": "rotated-value"}
	r.clock.advance(time.Minute)
	r.settle()
	r.expect(id, model.ExecutionSuccess, "nap=SUCCESS")
}

// A lease renewed after it was listed as expired stays with its replica.
func TestReap_ALiveLeaseIsLeftAlone(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	id := r.start(nil).ID
	task := r.claim()[0].Task
	ref := model.TaskRef{ProjectID: project, ExecutionID: id, TaskRunID: task.ID}
	if err := r.engine.reapOne(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	r.expect(id, model.ExecutionRunning, "a=RUNNING")
}

func TestAdmit_QueuedRunsKeepTheirPlace(t *testing.T) {
	queued := []model.ActiveExecution{{ID: "r", State: model.ExecutionRunning}, {ID: "q", State: model.ExecutionQueued}}
	def := &spec.Definition{MaxConcurrent: 2, ConcurrencyStrategy: spec.StrategyQueue}
	// A slot is free, but a run is already waiting for it.
	if got := admit(def, queued); !got.Queue {
		t.Errorf("jumped the queue: %+v", got)
	}
	def.ConcurrencyStrategy = spec.StrategyCancelRunning
	def.MaxConcurrent = 1
	if got := admit(def, queued); strings.Join(got.CancelIDs, " ") != "r q" {
		t.Errorf("cancels %v", got.CancelIDs)
	}
}

// Every kind of trigger goes through the same checks, limits and error branch.
func TestStart_EveryTriggerKindBehavesTheSame(t *testing.T) {
	for _, kind := range []string{"manual", "schedule", "webhook", "flow", "backfill"} {
		r := newRig(t, flow("  - {id: a, type: fail}\nerrors:\n  - {id: h, type: log, message: x}\n",
			"inputs:\n  - {id: n, type: INT, required: true}\nmax_concurrent: 1\nconcurrency_strategy: cancel\n"))
		req := StartRequest{ProjectID: project, WorkflowID: workflow, TriggerKind: kind}
		var ie *spec.InputError
		if _, _, err := r.engine.Start(context.Background(), req); !errors.As(err, &ie) {
			t.Errorf("%s: inputs not checked: %v", kind, err)
		}
		req.Inputs = map[string]any{"n": 1}
		exec, _, err := r.engine.Start(context.Background(), req)
		if err != nil {
			t.Fatal(kind, err)
		}
		if _, _, err := r.engine.Start(context.Background(), req); !errors.Is(err, model.ErrConcurrencyLimit) {
			t.Errorf("%s: limit not applied: %v", kind, err)
		}
		r.settle()
		r.expect(exec.ID, model.ExecutionFailed, "a=FAILED h=SUCCESS")
	}
}

func TestRun_AJobThatCannotBeRunFailsTheTask(t *testing.T) {
	r := newRig(t, flow("  - {id: a, type: log, message: x}\n"))
	id := r.start(nil).ID
	r.engine.evaluator = evaluatorFunc(func(context.Context, tmpl.Job) (tmpl.Reply, error) {
		return tmpl.Reply{}, tmpl.ErrBadJob
	})
	r.settle()
	r.expect(id, model.ExecutionFailed, "a=FAILED")
}

func TestValidate_OneBudgetForTheDefinition(t *testing.T) {
	var tasks strings.Builder
	for i := range 21 {
		fmt.Fprintf(&tasks, "  - {id: t%d, type: log, message: \"{{ inputs.a matches 'x' }}\"}\n", i)
	}
	if _, err := Validate([]byte(flow(tasks.String()))); err == nil {
		t.Fatal("21 patterns accepted")
	}
}
