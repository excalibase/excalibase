//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

func newRun(project, workflowID, executionID, key string) model.NewExecution {
	return model.NewExecution{
		Execution: model.Execution{
			ID: executionID, ProjectID: project, WorkflowID: workflowID, Revision: 1,
			TriggerKind: "manual", IdempotencyKey: key, StartedBy: "u-1", Inputs: json.RawMessage(`{"day":"x"}`),
		},
		Tasks: []model.TaskRun{
			{ID: executionID + "_a", Key: "a", Type: "log", MaxAttempts: 3, State: model.TaskQueued},
			{ID: executionID + "_b", Key: "b", Type: "log", MaxAttempts: 1, State: model.TaskWaiting},
		},
	}
}

func admitAll([]model.ActiveExecution) model.Admission { return model.Admission{} }

func startRun(t *testing.T, store *Store, project, workflowID, executionID, key string) model.Execution {
	t.Helper()
	execution, created, err := store.StartExecution(context.Background(), newRun(project, workflowID, executionID, key), admitAll)
	if err != nil || !created {
		t.Fatalf("start %s: created=%v err=%v", executionID, created, err)
	}
	return execution
}

func claimRequest() model.ClaimRequest {
	return model.ClaimRequest{Now: time.Now().Add(time.Second), Limit: 10, PerProject: 10, Lease: time.Minute}
}

func claimOneTask(t *testing.T, store *Store) model.Claim {
	t.Helper()
	claims, err := store.ClaimTasks(context.Background(), claimRequest())
	if err != nil || len(claims) != 1 {
		t.Fatalf("claim = %d tasks, %v; want 1", len(claims), err)
	}
	return claims[0]
}

// seedDaily gives project a the workflow most cases run.
func seedDaily(t *testing.T, store *Store) {
	t.Helper()
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")
}

func checkStartExecutionWritesTheRunItsTasksAndHistory(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	execution := startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	if execution.State != model.ExecutionRunning || execution.StartedAt == nil || execution.CreatedAt.IsZero() {
		t.Errorf("execution = %+v", execution)
	}
	tasks, err := store.ListTaskRuns(ctx, wfProjectA, "wfx_1")
	if err != nil || len(tasks) != 2 || tasks[0].Key != "a" || tasks[0].State != model.TaskQueued || tasks[1].State != model.TaskWaiting {
		t.Fatalf("tasks = %+v, %v", tasks, err)
	}
	history, err := store.ListHistory(ctx, wfProjectA, "wfx_1")
	if err != nil || len(history) != 3 || history[0].To != "RUNNING" || history[0].Actor != "u-1" {
		t.Errorf("history = %+v, %v", history, err)
	}
}

func checkStartExecutionReturnsTheRunThatAlreadyTookTheKey(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "k-1")
	again, created, err := store.StartExecution(ctx, newRun(wfProjectA, "wf_1", "wfx_2", "k-1"), admitAll)
	if err != nil || created || again.ID != "wfx_1" {
		t.Fatalf("second start = %s created=%v err=%v; want wfx_1, false", again.ID, created, err)
	}
	list, _ := store.ListExecutions(ctx, wfProjectA, model.ExecutionFilter{})
	if len(list) != 1 {
		t.Errorf("executions = %d, want 1", len(list))
	}
}

func checkStartExecutionObeysTheAdmission(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")

	var seen []model.ActiveExecution
	_, _, err := store.StartExecution(ctx, newRun(wfProjectA, "wf_1", "wfx_2", ""), func(active []model.ActiveExecution) model.Admission {
		seen = active
		return model.Admission{Reject: true}
	})
	if !errors.Is(err, model.ErrConcurrencyLimit) || len(seen) != 1 || seen[0].ID != "wfx_1" {
		t.Fatalf("rejected start: err=%v active=%+v", err, seen)
	}
	queued, created, err := store.StartExecution(ctx, newRun(wfProjectA, "wf_1", "wfx_3", ""), func([]model.ActiveExecution) model.Admission {
		return model.Admission{Queue: true}
	})
	if err != nil || !created || queued.State != model.ExecutionQueued || queued.StartedAt != nil {
		t.Fatalf("queued start = %+v created=%v err=%v", queued, created, err)
	}
	if list, _ := store.ListExecutions(ctx, wfProjectA, model.ExecutionFilter{}); len(list) != 2 {
		t.Errorf("executions = %d, want 2 (the rejected one wrote nothing)", len(list))
	}
}

// Concurrent starts see each other: the workflow row is their turn.
func checkStartExecutionSerialisesConcurrencyDecisions(t *testing.T, store *Store) {
	seedDaily(t, store)
	admitOne := func(active []model.ActiveExecution) model.Admission {
		// Long enough for every other start to arrive while this one decides.
		time.Sleep(100 * time.Millisecond)
		return model.Admission{Reject: len(active) > 0}
	}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := store.StartExecution(context.Background(), newRun(wfProjectA, "wf_1", fmt.Sprintf("wfx_%d", i), ""), admitOne)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	admitted := 0
	for err := range results {
		if err == nil {
			admitted++
		} else if !errors.Is(err, model.ErrConcurrencyLimit) {
			t.Errorf("start: %v", err)
		}
	}
	if admitted != 1 {
		t.Errorf("admitted %d runs, want 1", admitted)
	}
}

func checkStartExecutionOfAnotherProjectsWorkflowIsNotFound(t *testing.T, store *Store) {
	seedDaily(t, store)
	_, _, err := store.StartExecution(context.Background(), newRun(wfProjectB, "wf_1", "wfx_1", ""), admitAll)
	wantNotFound(t, "StartExecution", err)
}

func checkPromoteQueuedStartsTheChosenRuns(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	queue := func([]model.ActiveExecution) model.Admission { return model.Admission{Queue: true} }
	if _, _, err := store.StartExecution(ctx, newRun(wfProjectA, "wf_1", "wfx_1", ""), queue); err != nil {
		t.Fatal(err)
	}
	refs, err := store.QueuedWorkflows(ctx, 10)
	if err != nil || len(refs) != 1 || refs[0] != (model.ExecutionRef{ProjectID: wfProjectA, WorkflowID: "wf_1", ID: "wfx_1"}) {
		t.Fatalf("queued workflows = %+v, %v", refs, err)
	}
	pickAll := func(active []model.ActiveExecution) []string { return []string{active[0].ID} }
	wantNotFound(t, "PromoteQueued", store.PromoteQueued(ctx, wfProjectB, "wf_1", pickAll))
	if err := store.PromoteQueued(ctx, wfProjectA, "wf_1", pickAll); err != nil {
		t.Fatalf("promote: %v", err)
	}
	got, _ := store.GetExecution(ctx, wfProjectA, "wfx_1")
	if got.State != model.ExecutionRunning || got.StartedAt == nil {
		t.Errorf("promoted = %+v", got)
	}
	if refs, _ := store.QueuedWorkflows(ctx, 10); len(refs) != 0 {
		t.Errorf("still queued: %+v", refs)
	}
}

func checkClaimTakesADueTaskOnceAndOpensItsAttempt(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")

	claim := claimOneTask(t, store)
	task := claim.Task
	if task.ID != "wfx_1_a" || task.State != model.TaskRunning || task.Attempts != 1 || task.LeaseToken == "" || task.LeaseExpiresAt == nil || task.ProjectID != wfProjectA {
		t.Errorf("claimed = %+v", task)
	}
	again, err := store.ClaimTasks(ctx, claimRequest())
	if err != nil || len(again) != 0 {
		t.Errorf("a claimed task was claimed again: %+v, %v", again, err)
	}
	attempts, err := store.ListAttempts(ctx, wfProjectA, task.ID)
	if err != nil || len(attempts) != 1 || attempts[0].State != model.AttemptRunning || attempts[0].Number != 1 {
		t.Errorf("attempts = %+v, %v", attempts, err)
	}
}

func checkClaimLeavesFutureSkippedAndQueuedRuns(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")

	early := claimRequest()
	early.Now = time.Now().Add(-time.Hour)
	skipped := claimRequest()
	skipped.SkipProjects = []string{wfProjectA}
	for name, request := range map[string]model.ClaimRequest{"not due": early, "skipped project": skipped} {
		if claims, err := store.ClaimTasks(ctx, request); err != nil || len(claims) != 0 {
			t.Errorf("%s: claimed %+v, %v", name, claims, err)
		}
	}
	mustExec(t, store, `UPDATE workflow_executions SET state = 'QUEUED' WHERE id = 'wfx_1'`)
	if claims, _ := store.ClaimTasks(ctx, claimRequest()); len(claims) != 0 {
		t.Errorf("a task of a queued run was claimed: %+v", claims)
	}
}

func checkClaimTakesAtMostPerProjectFromEach(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	seedWorkflow(t, store, wfProjectB, "wf_b", "daily")
	for i := range 3 {
		startRun(t, store, wfProjectA, "wf_1", fmt.Sprintf("wfx_a%d", i), "")
	}
	startRun(t, store, wfProjectB, "wf_b", "wfx_b", "")
	request := claimRequest()
	request.PerProject = 1
	claims, err := store.ClaimTasks(ctx, request)
	if err != nil || len(claims) != 2 {
		t.Fatalf("claims = %d, %v; want one per project", len(claims), err)
	}
	if claims[0].Task.ProjectID == claims[1].Task.ProjectID {
		t.Errorf("both claims from %s", claims[0].Task.ProjectID)
	}
}

func checkConcurrentClaimsNeverShareATask(t *testing.T, store *Store) {
	seedDaily(t, store)
	for i := range 6 {
		startRun(t, store, wfProjectA, "wf_1", fmt.Sprintf("wfx_%d", i), "")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	taken := map[string]int{}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claims, err := store.ClaimTasks(context.Background(), claimRequest())
			if err != nil {
				t.Errorf("claim: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, claim := range claims {
				taken[claim.Task.ID]++
			}
		}()
	}
	wg.Wait()
	if len(taken) != 6 {
		t.Errorf("claimed %d distinct tasks, want 6", len(taken))
	}
	for id, times := range taken {
		if times != 1 {
			t.Errorf("task %s claimed %d times", id, times)
		}
	}
}

func checkHeartbeatExtendsOnlyTheHeldLease(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	task := claimOneTask(t, store).Task

	if err := store.Heartbeat(ctx, wfProjectA, task.ID, task.LeaseToken, time.Hour); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	tasks, _ := store.ListTaskRuns(ctx, wfProjectA, "wfx_1")
	if !tasks[0].LeaseExpiresAt.After(*task.LeaseExpiresAt) {
		t.Errorf("lease not extended: %v then %v", task.LeaseExpiresAt, tasks[0].LeaseExpiresAt)
	}
	for name, call := range map[string]error{
		"other token":   store.Heartbeat(ctx, wfProjectA, task.ID, "other", time.Hour),
		"other project": store.Heartbeat(ctx, wfProjectB, task.ID, task.LeaseToken, time.Hour),
	} {
		if !errors.Is(call, model.ErrLeaseLost) {
			t.Errorf("%s = %v, want ErrLeaseLost", name, call)
		}
	}
}

func checkExpiredLeasesAndOverdueExecutions(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	run := newRun(wfProjectA, "wf_1", "wfx_1", "")
	deadline := time.Now().Add(time.Hour)
	run.Execution.DeadlineAt = &deadline
	if _, _, err := store.StartExecution(ctx, run, admitAll); err != nil {
		t.Fatal(err)
	}
	claimOneTask(t, store)

	if refs, err := store.ExpiredLeases(ctx, time.Now(), 10); err != nil || len(refs) != 0 {
		t.Errorf("live lease listed: %+v, %v", refs, err)
	}
	refs, err := store.ExpiredLeases(ctx, time.Now().Add(2*time.Minute), 10)
	want := model.TaskRef{ProjectID: wfProjectA, ExecutionID: "wfx_1", TaskRunID: "wfx_1_a"}
	if err != nil || len(refs) != 1 || refs[0] != want {
		t.Errorf("expired = %+v, %v", refs, err)
	}
	if overdue, _ := store.OverdueExecutions(ctx, time.Now(), 10); len(overdue) != 0 {
		t.Errorf("overdue before the deadline: %+v", overdue)
	}
	overdue, err := store.OverdueExecutions(ctx, time.Now().Add(2*time.Hour), 10)
	if err != nil || len(overdue) != 1 || overdue[0].ID != "wfx_1" {
		t.Errorf("overdue = %+v, %v", overdue, err)
	}
}

func finishA(snapshot model.Snapshot) (model.Changes, error) {
	return model.Changes{Tasks: []model.TaskChange{
		{ID: snapshot.Execution.ID + "_a", State: model.TaskSuccess, Outputs: json.RawMessage(`{"n":1}`), AttemptState: model.AttemptSuccess, LogTail: "done"},
		{ID: snapshot.Execution.ID + "_b", State: model.TaskQueued},
	}}, nil
}

func checkDecideAppliesTaskAndAttemptChanges(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claimOneTask(t, store)

	var snapshot model.Snapshot
	err := store.Decide(ctx, wfProjectA, "wfx_1", func(s model.Snapshot) (model.Changes, error) {
		snapshot = s
		return finishA(s)
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	if len(snapshot.Tasks) != 2 || snapshot.Revision.SourceYAML != "id: daily" || snapshot.Tasks[0].LeaseToken == "" {
		t.Errorf("snapshot = %+v", snapshot)
	}
	tasks, _ := store.ListTaskRuns(ctx, wfProjectA, "wfx_1")
	done := tasks[0]
	if done.State != model.TaskSuccess || done.LeaseToken != "" || done.LeaseExpiresAt != nil || done.EndedAt == nil || string(done.Outputs) != `{"n": 1}` {
		t.Errorf("finished task = %+v", done)
	}
	if tasks[1].State != model.TaskQueued || tasks[1].EndedAt != nil {
		t.Errorf("unlocked task = %+v", tasks[1])
	}
	attempts, _ := store.ListAttempts(ctx, wfProjectA, done.ID)
	if attempts[0].State != model.AttemptSuccess || attempts[0].LogTail != "done" || attempts[0].EndedAt == nil {
		t.Errorf("attempt = %+v", attempts[0])
	}
}

func checkDecideRetryRefundAndExecutionEnd(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claimOneTask(t, store)
	later := time.Now().Add(time.Hour)
	err := store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
		return model.Changes{Tasks: []model.TaskChange{{ID: "wfx_1_a", State: model.TaskQueued, Reason: model.ReasonSleeping, AvailableAt: &later, RefundAttempt: true}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tasks, _ := store.ListTaskRuns(ctx, wfProjectA, "wfx_1")
	if tasks[0].Attempts != 0 || tasks[0].Reason != model.ReasonSleeping || !tasks[0].AvailableAt.After(time.Now().Add(50*time.Minute)) {
		t.Errorf("sleeping task = %+v", tasks[0])
	}
	if attempts, _ := store.ListAttempts(ctx, wfProjectA, "wfx_1_a"); len(attempts) != 0 {
		t.Errorf("a refunded claim keeps its attempt row: %+v", attempts)
	}
	// A refunded claim leaves its attempt number free for the next claim.
	wake := claimRequest()
	wake.Now = later.Add(time.Second)
	claims, err := store.ClaimTasks(ctx, wake)
	if err != nil || len(claims) != 1 || claims[0].Task.Attempts != 1 || claims[0].PriorReason != model.ReasonSleeping {
		t.Fatalf("second claim = %+v, %v", claims, err)
	}
	err = store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
		return model.Changes{ExecutionState: model.ExecutionFailed, ExecutionError: "a failed", Actor: "u-9"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetExecution(ctx, wfProjectA, "wfx_1")
	if got.State != model.ExecutionFailed || got.EndedAt == nil || got.ErrorSummary != "a failed" {
		t.Errorf("execution = %+v", got)
	}
	history, _ := store.ListHistory(ctx, wfProjectA, "wfx_1")
	last := history[len(history)-1]
	if last.From != "RUNNING" || last.To != "FAILED" || last.Actor != "u-9" {
		t.Errorf("last history = %+v", last)
	}
}

func checkDecideWritesNothingWhenTheDecisionFails(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	boom := errors.New("boom")
	for name, fn := range map[string]func(model.Snapshot) (model.Changes, error){
		"fn error": func(s model.Snapshot) (model.Changes, error) {
			return model.Changes{ExecutionState: model.ExecutionFailed}, boom
		},
		"foreign task id": func(model.Snapshot) (model.Changes, error) {
			return model.Changes{ExecutionState: model.ExecutionFailed, Tasks: []model.TaskChange{{ID: "someone_else", State: model.TaskFailed}}}, nil
		},
	} {
		if err := store.Decide(ctx, wfProjectA, "wfx_1", fn); err == nil {
			t.Errorf("%s: decide succeeded", name)
		}
	}
	if got, _ := store.GetExecution(ctx, wfProjectA, "wfx_1"); got.State != model.ExecutionRunning {
		t.Errorf("state = %s after failed decisions", got.State)
	}
	wantNotFound(t, "Decide", store.Decide(ctx, wfProjectB, "wfx_1", finishA))
}

// A log tail over the column's bound keeps its end instead of failing the decision.
func checkDecideKeepsTheEndOfAnOversizedLogTail(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claimOneTask(t, store)
	err := store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
		tail := strings.Repeat("é", 40*1024) + "END"
		return model.Changes{Tasks: []model.TaskChange{{ID: "wfx_1_a", State: model.TaskFailed, AttemptState: model.AttemptFailed, LogTail: tail}}}, nil
	})
	if err != nil {
		t.Fatalf("decide: %v", err)
	}
	attempts, _ := store.ListAttempts(ctx, wfProjectA, "wfx_1_a")
	if got := attempts[0].LogTail; len(got) > 64*1024 || !strings.HasSuffix(got, "END") {
		t.Errorf("tail = %d bytes", len(got))
	}
}

// Claims write history, which takes a key-share lock on the run a decision holds:
// the two must never deadlock, and no decision may overwrite a claim it did not see.
func checkDecideAndClaimRunTogether(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	for i := range 10 {
		startRun(t, store, wfProjectA, "wf_1", fmt.Sprintf("wfx_%d", i), "")
	}
	killQueued := func(s model.Snapshot) (model.Changes, error) {
		changes := model.Changes{ExecutionState: model.ExecutionKilling}
		for _, task := range s.Tasks {
			if task.State == model.TaskQueued {
				changes.Tasks = append(changes.Tasks, model.TaskChange{ID: task.ID, State: model.TaskKilled})
			}
		}
		time.Sleep(20 * time.Millisecond)
		return changes, nil
	}
	var wg sync.WaitGroup
	var claimed []model.Claim
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 10 {
			if err := store.Decide(ctx, wfProjectA, fmt.Sprintf("wfx_%d", i), killQueued); err != nil {
				t.Errorf("decide: %v", err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		claimed = claimOneByOne(t, store, 20)
	}()
	wg.Wait()
	for _, claim := range claimed {
		tasks, _ := store.ListTaskRuns(ctx, wfProjectA, claim.Task.ExecutionID)
		if !slices.ContainsFunc(tasks, func(task model.TaskRun) bool { return task.ID == claim.Task.ID && task.State == model.TaskRunning }) {
			t.Errorf("claimed task %s was overwritten by a decision", claim.Task.ID)
		}
	}
}

// The exact interleaving that must not deadlock: a claim holds a task, the
// decision holds the run and waits for that task, then the claim writes history.
func checkDecideWaitsForAClaimInFlight(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claim, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = claim.Rollback() }()
	if _, err := claim.Exec(`SELECT 1 FROM workflow_task_runs WHERE id = 'wfx_1_a' FOR NO KEY UPDATE`); err != nil {
		t.Fatal(err)
	}
	decided := make(chan error, 1)
	go func() {
		decided <- store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) { return model.Changes{}, nil })
	}()
	waitUntilBlocked(t, store)
	if err := writeHistory(ctx, claim, wfProjectA, "wfx_1", model.HistoryEntry{To: "RUNNING", Actor: model.ActorSystem}); err != nil {
		t.Fatalf("claim history while a decision holds the run: %v", err)
	}
	if err := claim.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-decided; err != nil {
		t.Errorf("decide: %v", err)
	}
}

// waitUntilBlocked returns once a session of this database waits on a lock.
func waitUntilBlocked(t *testing.T, store *Store) {
	t.Helper()
	for range 500 {
		var waiting int
		if err := store.db.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the decision never waited for the claim")
}

// claimOneByOne claims a task at a time, spread over the decisions it runs against.
func claimOneByOne(t *testing.T, store *Store, times int) []model.Claim {
	var claimed []model.Claim
	for range times {
		claims, err := store.ClaimTasks(context.Background(), model.ClaimRequest{Now: time.Now().Add(time.Second), Limit: 1, PerProject: 1, Lease: time.Minute})
		if err != nil {
			t.Errorf("claim: %v", err)
		}
		claimed = append(claimed, claims...)
		time.Sleep(10 * time.Millisecond)
	}
	return claimed
}

func checkListExecutionsFiltersAndScopes(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	seedWorkflow(t, store, wfProjectA, "wf_2", "other")
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	startRun(t, store, wfProjectA, "wf_2", "wfx_2", "")

	for name, tc := range map[string]struct {
		filter model.ExecutionFilter
		want   []string
	}{
		"all, newest first": {model.ExecutionFilter{}, []string{"wfx_2", "wfx_1"}},
		"by workflow":       {model.ExecutionFilter{WorkflowID: "wf_1"}, []string{"wfx_1"}},
		"by state":          {model.ExecutionFilter{State: model.ExecutionFailed}, []string{}},
		"by trigger":        {model.ExecutionFilter{TriggerKind: "schedule"}, []string{}},
		"since later":       {model.ExecutionFilter{Since: time.Now().Add(time.Hour)}, []string{}},
		"until earlier":     {model.ExecutionFilter{Until: time.Now().Add(-time.Hour)}, []string{}},
		"limit":             {model.ExecutionFilter{Limit: 1}, []string{"wfx_2"}},
	} {
		list, err := store.ListExecutions(ctx, wfProjectA, tc.filter)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := []string{}
		for _, execution := range list {
			got = append(got, execution.ID)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
	if list, _ := store.ListExecutions(ctx, wfProjectB, model.ExecutionFilter{}); len(list) != 0 {
		t.Errorf("project b sees %d runs", len(list))
	}
}

func checkRunRecordsOfAnotherProjectAreNotFound(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	_, err := store.GetExecution(ctx, wfProjectB, "wfx_1")
	wantNotFound(t, "GetExecution", err)
	_, err = store.ListTaskRuns(ctx, wfProjectB, "wfx_1")
	wantNotFound(t, "ListTaskRuns", err)
	_, err = store.ListHistory(ctx, wfProjectB, "wfx_1")
	wantNotFound(t, "ListHistory", err)
	_, err = store.ListAttempts(ctx, wfProjectB, "wfx_1_a")
	wantNotFound(t, "ListAttempts", err)
	_, err = store.ListExecutionAttempts(ctx, wfProjectB, "wfx_1")
	wantNotFound(t, "ListExecutionAttempts", err)
	claimOneTask(t, store)
	if attempts, err := store.ListExecutionAttempts(ctx, wfProjectA, "wfx_1"); err != nil || len(attempts) != 1 || attempts[0].TaskRunID != "wfx_1_a" {
		t.Errorf("attempts of the run = %+v, %v", attempts, err)
	}
}
