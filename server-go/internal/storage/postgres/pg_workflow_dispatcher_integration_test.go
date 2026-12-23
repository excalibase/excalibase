//go:build integration

package postgres

// The workflow dispatcher against the real store: what an in-memory store cannot
// prove about replicas, leases and locks.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

var (
	_ engine.Store         = (*Store)(nil)
	_ engine.ScheduleStore = (*Store)(nil)
)

type noSecrets struct{}

func (noSecrets) GetAll(string) (map[string]string, error) { return map[string]string{}, nil }

type alwaysRuns struct{}

func (alwaysRuns) CheckRunning(context.Context, string) (bool, error) { return true, nil }

const (
	runProject = "wf-run-project"
	runFlow    = "wf_run"
)

type dispatch struct {
	t       *testing.T
	store   *Store
	sandbox string
}

func buildEvaluator(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "excalibase-wfeval")
	out, err := exec.Command("go", "build", "-o", path, "github.com/excalibase/provisioning-poc/cmd/wfeval").CombinedOutput()
	if err != nil {
		t.Fatalf("build the evaluator: %v: %s", err, out)
	}
	return path
}

func (d dispatch) replica() *engine.Engine {
	d.t.Helper()
	e, err := engine.New(engine.Config{Store: d.store, Secrets: noSecrets{}, Gate: alwaysRuns{},
		Evaluator: tmpl.NewSandbox(tmpl.Options{Path: d.sandbox}), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		d.t.Fatal(err)
	}
	return e
}

func (d dispatch) save(source string) {
	d.t.Helper()
	def, err := engine.Validate([]byte(source))
	if err != nil {
		d.t.Fatal(err)
	}
	compiled, err := json.Marshal(def)
	if err != nil {
		d.t.Fatal(err)
	}
	mustExec(d.t, d.store, `DELETE FROM workflows WHERE project_id = $1`, runProject)
	wf := model.Workflow{ID: runFlow, ProjectID: runProject, Slug: "run", Name: "run", Enabled: true}
	rev := model.Revision{SourceYAML: source, Compiled: compiled, Checksum: "c"}
	if err := d.store.CreateWorkflow(context.Background(), wf, rev); err != nil {
		d.t.Fatal(err)
	}
}

func (d dispatch) start(e *engine.Engine, key string) model.Execution {
	d.t.Helper()
	execution, _, err := e.Start(context.Background(), engine.StartRequest{ProjectID: runProject, WorkflowID: runFlow,
		TriggerKind: "manual", IdempotencyKey: key})
	if err != nil {
		d.t.Fatal(err)
	}
	return execution
}

func (d dispatch) state(id string) model.ExecutionState {
	d.t.Helper()
	execution, err := d.store.GetExecution(context.Background(), runProject, id)
	if err != nil {
		d.t.Fatal(err)
	}
	return execution.State
}

// tasks renders "key=STATE/attempts" in workflow order.
func (d dispatch) tasks(id string) string {
	d.t.Helper()
	runs, err := d.store.ListTaskRuns(context.Background(), runProject, id)
	if err != nil {
		d.t.Fatal(err)
	}
	parts := make([]string, len(runs))
	for i, run := range runs {
		parts[i] = fmt.Sprintf("%s=%s/%d", run.Key, run.State, run.Attempts)
	}
	return strings.Join(parts, " ")
}

// tick runs one round on every replica at the same time until done says so.
func (d dispatch) tick(done func() bool, replicas ...*engine.Engine) {
	d.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !done(); {
		if time.Now().After(deadline) {
			d.t.Fatal("the runs never got there")
		}
		var wg sync.WaitGroup
		for _, replica := range replicas {
			wg.Add(1)
			go func() {
				defer wg.Done()
				replica.Tick(context.Background())
				replica.Wait()
			}()
		}
		wg.Wait()
		time.Sleep(20 * time.Millisecond)
	}
}

func (d dispatch) ends(state model.ExecutionState, id string) func() bool {
	return func() bool { return d.state(id) == state }
}

func wideFlow() string {
	var source, keys strings.Builder
	source.WriteString("id: run\ntasks:\n")
	for i := range 12 {
		fmt.Fprintf(&source, "  - {id: t%d, type: log, message: x}\n", i)
		fmt.Fprintf(&keys, "t%d, ", i)
	}
	source.WriteString("  - {id: join, type: log, message: x, depends_on: [" + strings.TrimSuffix(keys.String(), ", ") + "]}\n")
	return source.String()
}

func TestWorkflowDispatcher(t *testing.T) {
	d := dispatch{t: t, store: testStore(t), sandbox: buildEvaluator(t)}
	seedProject(t, d.store, "wf-run-user", "wf-run-org", runProject)
	for _, c := range []struct {
		name string
		run  func(dispatch)
	}{
		{"two replicas run each attempt once and a join unlocks once", checkReplicasShareARun},
		{"a dead replica's task runs again", checkDeadReplica},
		{"the same key is the same run and queued runs start in order", checkQueueOrder},
		{"a kill reaches KILLED", checkKill},
		{"retries and waits keep the attempt numbers", checkRetriesAndWaits},
		{"two replicas fire a schedule once", checkSchedules},
		{"a restart reopens what failed", checkRestart},
	} {
		t.Run(c.name, func(t *testing.T) {
			d.t = t
			c.run(d)
		})
	}
}

func checkReplicasShareARun(d dispatch) {
	d.save(wideFlow())
	first, second := d.replica(), d.replica()
	id := d.start(first, "").ID
	d.tick(d.ends(model.ExecutionSuccess, id), first, second)
	runs, err := d.store.ListTaskRuns(context.Background(), runProject, id)
	if err != nil {
		d.t.Fatal(err)
	}
	for _, run := range runs {
		attempts, err := d.store.ListAttempts(context.Background(), runProject, run.ID)
		if err != nil || len(attempts) != 1 || run.Attempts != 1 {
			d.t.Errorf("%s ran %d times (%v)", run.Key, len(attempts), err)
		}
	}
	history, err := d.store.ListHistory(context.Background(), runProject, id)
	if err != nil {
		d.t.Fatal(err)
	}
	unlocked := 0
	for _, entry := range history {
		if entry.TaskRunID == runs[len(runs)-1].ID && entry.To == string(model.TaskQueued) {
			unlocked++
		}
	}
	if unlocked != 1 {
		d.t.Errorf("the join was queued %d times", unlocked)
	}
}

func checkDeadReplica(d dispatch) {
	d.save("id: run\ntasks:\n  - {id: a, type: set, values: {v: 1}}\n")
	alive := d.replica()
	id := d.start(alive, "").ID
	claims, err := d.store.ClaimTasks(context.Background(), model.ClaimRequest{Now: time.Now(), Limit: 1, PerProject: 1, Lease: time.Second})
	if err != nil || len(claims) != 1 {
		d.t.Fatal(len(claims), err)
	}
	d.tick(d.ends(model.ExecutionSuccess, id), alive)
	if got := d.tasks(id); got != "a=SUCCESS/2" {
		d.t.Error(got)
	}
	attempts, err := d.store.ListAttempts(context.Background(), runProject, claims[0].Task.ID)
	if err != nil || len(attempts) != 2 || attempts[0].State != model.AttemptLost {
		d.t.Errorf("%+v %v", attempts, err)
	}
	if err := d.store.Heartbeat(context.Background(), runProject, claims[0].Task.ID, claims[0].Task.LeaseToken, time.Minute); !errors.Is(err, model.ErrLeaseLost) {
		d.t.Errorf("the dead replica still holds it: %v", err)
	}
}

func checkQueueOrder(d dispatch) {
	d.save("id: run\nmax_concurrent: 1\nconcurrency_strategy: queue\ntasks:\n  - {id: a, type: log, message: x}\n")
	first, second := d.replica(), d.replica()
	ids := []string{d.start(first, "k1").ID, d.start(second, "k2").ID, d.start(first, "k3").ID}
	if again := d.start(second, "k2"); again.ID != ids[1] {
		d.t.Fatalf("the same key made another run")
	}
	d.tick(func() bool {
		return d.state(ids[2]) == model.ExecutionSuccess
	}, first, second)
	var ends []time.Time
	for _, id := range ids {
		execution, err := d.store.GetExecution(context.Background(), runProject, id)
		if err != nil || execution.State != model.ExecutionSuccess || execution.StartedAt == nil {
			d.t.Fatalf("%+v %v", execution, err)
		}
		ends = append(ends, *execution.EndedAt)
	}
	if !slices.IsSortedFunc(ends, time.Time.Compare) {
		d.t.Errorf("ended out of order: %v", ends)
	}
}

func checkKill(d dispatch) {
	d.save("id: run\ntasks:\n  - {id: nap, type: sleep, duration: 1h}\n  - {id: b, type: log, message: x, depends_on: nap}\n")
	replica := d.replica()
	id := d.start(replica, "").ID
	d.tick(func() bool { return d.tasks(id) == "nap=QUEUED/0 b=WAITING/0" }, replica)
	if err := replica.Kill(context.Background(), runProject, id, "u-1"); err != nil {
		d.t.Fatal(err)
	}
	d.tick(d.ends(model.ExecutionKilled, id), replica)
	if got := d.tasks(id); got != "nap=KILLED/0 b=KILLED/0" {
		d.t.Error(got)
	}
}

func checkRetriesAndWaits(d dispatch) {
	d.save("id: run\ntasks:\n  - {id: nap, type: sleep, duration: 1s}\n  - {id: a, type: fail, depends_on: nap, retry: {max_attempts: 3, delay: 1s}}\n")
	first, second := d.replica(), d.replica()
	id := d.start(first, "").ID
	d.tick(d.ends(model.ExecutionFailed, id), first, second)
	if got := d.tasks(id); got != "nap=SUCCESS/1 a=FAILED/3" {
		d.t.Error(got)
	}
}

func checkSchedules(d dispatch) {
	d.save("id: run\ntriggers:\n  - {id: tick, type: schedule, cron: \"@hourly\", timezone: Asia/Ho_Chi_Minh}\ntasks:\n  - {id: a, type: log, message: x}\n")
	ctx := context.Background()
	replica := func() *engine.Engine {
		e, err := engine.New(engine.Config{Store: d.store, Schedules: d.store, Secrets: noSecrets{}, Gate: alwaysRuns{},
			Evaluator: tmpl.NewSandbox(tmpl.Options{Path: d.sandbox}), Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			d.t.Fatal(err)
		}
		return e
	}
	first, second := replica(), replica()
	first.Tick(ctx) // reads the schedule from the saved revision
	mustExec(d.t, d.store, `UPDATE workflow_triggers SET next_fire_at = date_trunc('hour', now()) WHERE project_id = $1`, runProject)
	done := func() bool {
		runs, err := d.store.ListExecutions(ctx, runProject, model.ExecutionFilter{TriggerKind: "schedule"})
		if err != nil {
			d.t.Fatal(err)
		}
		return len(runs) > 0 && runs[0].State == model.ExecutionSuccess
	}
	d.tick(done, first, second)
	d.tick(done, first, second)
	runs, err := d.store.ListExecutions(ctx, runProject, model.ExecutionFilter{TriggerKind: "schedule"})
	if err != nil || len(runs) != 1 {
		d.t.Fatalf("%d runs %v", len(runs), err)
	}
	due, err := d.store.DueSchedules(ctx, time.Now(), 10)
	if err != nil || len(due) != 0 {
		d.t.Errorf("still due: %+v %v", due, err)
	}
	if pending, err := d.store.UnsyncedSchedules(ctx, 10); err != nil || len(pending) != 0 {
		d.t.Errorf("still unsynced: %d %v", len(pending), err)
	}
}

func checkRestart(d dispatch) {
	d.save("id: run\ntasks:\n  - {id: ok, type: set, values: {v: 1}}\n  - {id: bad, type: fail, depends_on: ok, retry: {max_attempts: 2}}\n")
	replica := d.replica()
	id := d.start(replica, "").ID
	d.tick(d.ends(model.ExecutionFailed, id), replica)
	if err := replica.Restart(context.Background(), runProject, id, "u-1"); err != nil {
		d.t.Fatal(err)
	}
	d.tick(d.ends(model.ExecutionFailed, id), replica)
	if got := d.tasks(id); got != "ok=SUCCESS/1 bad=FAILED/4" {
		d.t.Error(got)
	}
	mustExec(d.t, d.store, `UPDATE workflow_executions SET restart_count = $2 WHERE id = $1`, id, model.MaxRestarts)
	if err := replica.Restart(context.Background(), runProject, id, "u-1"); !errors.Is(err, model.ErrRestartLimit) {
		d.t.Errorf("past the limit: %v", err)
	}
	if err := replica.Restart(context.Background(), "another-project", id, "u-1"); !errors.Is(err, model.ErrNotFound) {
		d.t.Errorf("another project: %v", err)
	}
}
