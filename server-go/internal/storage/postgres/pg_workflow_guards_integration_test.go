//go:build integration && wfreview

// Unfinished tests for the review of the workflow tables: the fixes they ask for are not written yet.
// The wfreview tag keeps them out of every run until then.

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

func queueAll([]model.ActiveExecution) model.Admission { return model.Admission{Queue: true} }

func queueRun(t *testing.T, store *Store, workflowID, executionID string) {
	t.Helper()
	if _, _, err := store.StartExecution(context.Background(), newRun(wfProjectA, workflowID, executionID, ""), queueAll); err != nil {
		t.Fatalf("queue %s: %v", executionID, err)
	}
}

// holdInstance locks a database's row the way its removal does first.
func holdInstance(t *testing.T, store *Store, project string) (deleteAndCommit func() error) {
	t.Helper()
	tx, err := store.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.Exec(`SELECT 1 FROM database_instances WHERE project_id = $1 FOR UPDATE`, project); err != nil {
		t.Fatal(err)
	}
	return func() error {
		if _, err := tx.Exec(`DELETE FROM database_instances WHERE project_id = $1`, project); err != nil {
			return err
		}
		return tx.Commit()
	}
}

// Deleting any database must not scan another tenant's history.
func checkEveryForeignKeyHasAnIndex(t *testing.T, store *Store) {
	rows, err := store.db.Query(`SELECT c.conrelid::regclass::text || ' ' || pg_get_constraintdef(c.oid) FROM pg_constraint c
		WHERE c.contype = 'f' AND c.conrelid::regclass::text LIKE 'workflow%' AND NOT EXISTS (
			SELECT 1 FROM pg_index i WHERE i.indrelid = c.conrelid AND i.indpred IS NULL
			  AND (string_to_array(i.indkey::text, ' ')::int2[])[1:cardinality(c.conkey)] @> c.conkey)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var missing string
		if err := rows.Scan(&missing); err != nil {
			t.Fatal(err)
		}
		t.Errorf("no index for %s", missing)
	}
}

// A start reads the unfinished runs, not the workflow's history.
func checkActiveRunsAreReadFromTheirOwnIndex(t *testing.T, store *Store) {
	seedDaily(t, store)
	mustExec(t, store, `INSERT INTO workflow_executions (id, project_id, workflow_id, revision, state, trigger_kind, ended_at)
		SELECT 'wfx_old_' || n, $1, 'wf_1', 1, 'SUCCESS', 'manual', NOW() FROM generate_series(1, 5000) n`, wfProjectA)
	mustExec(t, store, `ANALYZE workflow_executions`)
	rows, err := store.db.Query(`EXPLAIN `+activeExecutionsSQL, wfProjectA, "wf_1", maxActiveExecutions)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, line)
	}
	if joined := strings.Join(plan, "\n"); !strings.Contains(joined, "idx_workflow_executions_active") {
		t.Errorf("plan:\n%s", joined)
	}
}

func checkARefundWithoutAnAttemptRowKeepsTheCount(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claimOneTask(t, store)
	refund := func(model.Snapshot) (model.Changes, error) {
		return model.Changes{Tasks: []model.TaskChange{{ID: "wfx_1_a", State: model.TaskQueued, RefundAttempt: true}}}, nil
	}
	mustExec(t, store, `UPDATE workflow_attempts SET ended_at = NOW() WHERE task_run_id = 'wfx_1_a'`)
	if err := store.Decide(ctx, wfProjectA, "wfx_1", refund); err != nil {
		t.Fatal(err)
	}
	tasks, _ := store.ListTaskRuns(ctx, wfProjectA, "wfx_1")
	if tasks[0].Attempts != 1 {
		t.Errorf("attempts = %d, want 1: nothing was removed", tasks[0].Attempts)
	}
}

// One task that cannot be claimed never stops the others.
func checkOneBadTaskDoesNotStopTheBatch(t *testing.T, store *Store) {
	seedDaily(t, store)
	seedWorkflow(t, store, wfProjectB, "wf_b", "daily")
	startRun(t, store, wfProjectA, "wf_1", "wfx_bad", "")
	startRun(t, store, wfProjectB, "wf_b", "wfx_good", "")
	mustExec(t, store, `INSERT INTO workflow_attempts (project_id, task_run_id, attempt_no, state) VALUES ($1, 'wfx_bad_a', 1, 'LOST')`, wfProjectA)
	claim := claimOneTask(t, store)
	if claim.Task.ID != "wfx_good_a" {
		t.Errorf("claimed %s", claim.Task.ID)
	}
	tasks, _ := store.ListTaskRuns(context.Background(), wfProjectA, "wfx_bad")
	if tasks[0].State != model.TaskQueued || !tasks[0].AvailableAt.After(time.Now()) {
		t.Errorf("bad task = %+v, want it put off", tasks[0])
	}
}

func checkClaimPassesOverALockedDatabase(t *testing.T, store *Store) {
	seedDaily(t, store)
	seedWorkflow(t, store, wfProjectB, "wf_b", "daily")
	startRun(t, store, wfProjectA, "wf_1", "wfx_a", "")
	startRun(t, store, wfProjectB, "wf_b", "wfx_b", "")
	holdInstance(t, store, wfProjectA)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	claims, err := store.ClaimTasks(ctx, claimRequest())
	if err != nil || len(claims) != 1 || claims[0].Task.ProjectID != wfProjectB {
		t.Fatalf("claims = %+v, %v; want only project b's", claims, err)
	}
}

// Removing a database wins against every workflow write that is in flight.
func checkADatabaseRemovalNeverFailsBecauseOfWorkflows(t *testing.T, store *Store) {
	ctx := context.Background()
	writes := map[string]func() error{
		"decide": func() error {
			return store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
				return model.Changes{ExecutionState: model.ExecutionKilling}, nil
			})
		},
		"start": func() error {
			_, _, err := store.StartExecution(ctx, newRun(wfProjectA, "wf_1", "wfx_2", ""), admitAll)
			return err
		},
		"promote": func() error {
			return store.PromoteQueued(ctx, wfProjectA, "wf_1", func([]model.ActiveExecution) []string { return []string{"wfx_q"} })
		},
		"delete workflow": func() error { return store.DeleteWorkflow(ctx, wfProjectA, "wf_1") },
	}
	for name, write := range writes {
		seedProjectAgain(t, store)
		seedDaily(t, store)
		startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
		queueRun(t, store, "wf_1", "wfx_q")
		remove := holdInstance(t, store, wfProjectA)
		done := make(chan error, 1)
		go func() { done <- write() }()
		waitUntilBlocked(t, store)
		if err := remove(); err != nil {
			t.Errorf("%s: the removal failed: %v", name, err)
		}
		if err := <-done; !errors.Is(err, model.ErrNotFound) {
			t.Errorf("%s after the removal = %v, want ErrNotFound", name, err)
		}
	}
}

func checkClaimLeavesARunThatIsBeingPaused(t *testing.T, store *Store) {
	seedDaily(t, store)
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	pause, err := store.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pause.Rollback() }()
	if _, err := pause.Exec(`UPDATE workflow_executions SET state = 'PAUSED' WHERE id = 'wfx_1'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if claims, err := store.ClaimTasks(ctx, claimRequest()); err != nil || len(claims) != 0 {
		t.Errorf("claimed %+v, %v from a run being paused", claims, err)
	}
}

func checkClaimDoesNotWaitForALockedTask(t *testing.T, store *Store) {
	seedDaily(t, store)
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	startRun(t, store, wfProjectA, "wf_1", "wfx_2", "")
	other, err := store.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Rollback() }()
	if _, err := other.Exec(`SELECT 1 FROM workflow_task_runs WHERE id = 'wfx_1_a' FOR NO KEY UPDATE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	claims, err := store.ClaimTasks(ctx, claimRequest())
	if err != nil || len(claims) != 1 || claims[0].Task.ID != "wfx_2_a" {
		t.Errorf("claims = %+v, %v", claims, err)
	}
}

// Many claimers at once: a task one of them took is never taken again.
func checkManyClaimersTakeEachTaskOnce(t *testing.T, store *Store) {
	seedDaily(t, store)
	const runs = 150
	for i := range runs {
		startRun(t, store, wfProjectA, "wf_1", fmt.Sprintf("wfx_%d", i), "")
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	taken := map[string]int{}
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range runs / 8 {
				claims, err := store.ClaimTasks(context.Background(), model.ClaimRequest{Now: time.Now().Add(time.Second), Limit: 3, PerProject: runs, Lease: time.Minute})
				if err != nil {
					t.Errorf("claim: %v", err)
				}
				mu.Lock()
				for _, claim := range claims {
					taken[claim.Task.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	var again int
	if err := store.db.QueryRow(`SELECT count(*) FROM workflow_task_runs WHERE project_id = $1 AND attempt_count > 1`, wfProjectA).Scan(&again); err != nil {
		t.Fatal(err)
	}
	if again != 0 || len(taken) != runs {
		t.Errorf("claimed %d of %d, %d more than once", len(taken), runs, again)
	}
}

func heldTasks(t *testing.T, store *Store, executionID string) (held int) {
	t.Helper()
	if err := store.db.QueryRow(`SELECT count(*) FROM workflow_task_runs WHERE execution_id = $1 AND held`, executionID).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// Tasks of runs that are not running stay out of the claim's index.
func checkTasksAreHeldWhileTheirRunIsNotRunning(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	queueRun(t, store, "wf_1", "wfx_1")
	if held := heldTasks(t, store, "wfx_1"); held != 2 {
		t.Fatalf("queued run holds %d tasks, want 2", held)
	}
	if err := store.PromoteQueued(ctx, wfProjectA, "wf_1", func([]model.ActiveExecution) []string { return []string{"wfx_1"} }); err != nil {
		t.Fatal(err)
	}
	if held := heldTasks(t, store, "wfx_1"); held != 0 {
		t.Errorf("running run holds %d tasks", held)
	}
	for state, want := range map[model.ExecutionState]int{model.ExecutionPaused: 2, model.ExecutionRunning: 0} {
		err := store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
			return model.Changes{ExecutionState: state}, nil
		})
		if err != nil || heldTasks(t, store, "wfx_1") != want {
			t.Errorf("%s: holds %d, %v; want %d", state, heldTasks(t, store, "wfx_1"), err, want)
		}
	}
}

// Workflows that cannot be promoted never starve the newer ones.
func checkQueuedWorkflowsTakeTurns(t *testing.T, store *Store) {
	seedDaily(t, store)
	seedWorkflow(t, store, wfProjectA, "wf_2", "other")
	queueRun(t, store, "wf_1", "wfx_1")
	queueRun(t, store, "wf_2", "wfx_2")
	seen := map[string]bool{}
	for range 2 {
		refs, err := store.QueuedWorkflows(context.Background(), 1)
		if err != nil || len(refs) != 1 {
			t.Fatalf("queued = %+v, %v", refs, err)
		}
		seen[refs[0].WorkflowID] = true
	}
	if len(seen) != 2 {
		t.Errorf("two sweeps saw only %v", seen)
	}
}

func checkDeletingAWorkflowKillsItsQueuedRuns(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_run", "")
	queueRun(t, store, "wf_1", "wfx_1")
	if err := store.DeleteWorkflow(ctx, wfProjectA, "wf_1"); err != nil {
		t.Fatal(err)
	}
	run, _ := store.GetExecution(ctx, wfProjectA, "wfx_1")
	tasks, _ := store.ListTaskRuns(ctx, wfProjectA, "wfx_1")
	if run.State != model.ExecutionKilled || run.EndedAt == nil || tasks[0].State != model.TaskKilled || tasks[1].State != model.TaskKilled {
		t.Errorf("queued run = %s, tasks %s %s", run.State, tasks[0].State, tasks[1].State)
	}
	if running, _ := store.GetExecution(ctx, wfProjectA, "wfx_run"); running.State != model.ExecutionRunning {
		t.Errorf("the running run = %s, the engine ends it", running.State)
	}
	if refs, _ := store.QueuedWorkflows(ctx, 10); len(refs) != 0 {
		t.Errorf("still queued: %+v", refs)
	}
}

func checkPromotionMovesOnlyQueuedRuns(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	mustExec(t, store, `UPDATE workflow_executions SET state = 'SUCCESS', ended_at = NOW() WHERE id = 'wfx_1'`)
	if err := store.PromoteQueued(ctx, wfProjectA, "wf_1", func([]model.ActiveExecution) []string { return []string{"wfx_1"} }); err != nil {
		t.Fatal(err)
	}
	if run, _ := store.GetExecution(ctx, wfProjectA, "wfx_1"); run.State != model.ExecutionSuccess {
		t.Errorf("an ended run was promoted: %s", run.State)
	}
}

// Two promotions of one workflow see each other.
func checkPromotionsTakeTurns(t *testing.T, store *Store) {
	seedDaily(t, store)
	queueRun(t, store, "wf_1", "wfx_1")
	queueRun(t, store, "wf_1", "wfx_2")
	oneSlot := func(active []model.ActiveExecution) []string {
		time.Sleep(200 * time.Millisecond)
		for _, a := range active {
			if a.State == model.ExecutionRunning {
				return nil
			}
		}
		return []string{active[0].ID}
	}
	other := func(active []model.ActiveExecution) []string {
		ids := oneSlot(active)
		if len(ids) > 0 {
			return []string{active[len(active)-1].ID}
		}
		return nil
	}
	var wg sync.WaitGroup
	for _, pick := range []func([]model.ActiveExecution) []string{oneSlot, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := store.PromoteQueued(context.Background(), wfProjectA, "wf_1", pick); err != nil {
				t.Errorf("promote: %v", err)
			}
		}()
	}
	wg.Wait()
	list, _ := store.ListExecutions(context.Background(), wfProjectA, model.ExecutionFilter{State: model.ExecutionRunning})
	if len(list) != 1 {
		t.Errorf("running = %d, want 1", len(list))
	}
}

// A second decision reads the run as the first one left it.
func checkDecisionsOfOneRunTakeTurns(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	inside := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
			close(inside)
			time.Sleep(300 * time.Millisecond)
			return model.Changes{ExecutionState: model.ExecutionPaused}, nil
		})
	}()
	<-inside
	var seen model.ExecutionState
	err := store.Decide(ctx, wfProjectA, "wfx_1", func(s model.Snapshot) (model.Changes, error) {
		seen = s.Execution.State
		return model.Changes{}, nil
	})
	if err != nil || <-first != nil || seen != model.ExecutionPaused {
		t.Errorf("second decision saw %s, %v", seen, err)
	}
}

func checkAClosedAttemptStaysAsItWasClosed(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claimOneTask(t, store)
	for _, state := range []string{model.AttemptLost, model.AttemptSuccess} {
		err := store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
			return model.Changes{Tasks: []model.TaskChange{{ID: "wfx_1_a", AttemptState: state, LogTail: state}}}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	attempts, _ := store.ListAttempts(ctx, wfProjectA, "wfx_1_a")
	if attempts[0].State != model.AttemptLost || attempts[0].LogTail != model.AttemptLost {
		t.Errorf("attempt = %+v", attempts[0])
	}
}

func checkAnIdempotencyKeyBelongsToOneWorkflow(t *testing.T, store *Store) {
	seedDaily(t, store)
	seedWorkflow(t, store, wfProjectA, "wf_2", "other")
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "k-1")
	if run := startRun(t, store, wfProjectA, "wf_2", "wfx_2", "k-1"); run.ID != "wfx_2" {
		t.Errorf("run = %s", run.ID)
	}
}

// A dead worker's late result is refused: the lease is somebody else's now.
func checkDecideRefusesAStaleLease(t *testing.T, store *Store) {
	seedDaily(t, store)
	ctx := context.Background()
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	task := claimOneTask(t, store).Task
	finish := func(token string) error {
		return store.Decide(ctx, wfProjectA, "wfx_1", func(model.Snapshot) (model.Changes, error) {
			return model.Changes{ExecutionState: model.ExecutionSuccess, Tasks: []model.TaskChange{
				{ID: task.ID, State: model.TaskSuccess, LeaseToken: token}}}, nil
		})
	}
	if err := finish("stale"); !errors.Is(err, model.ErrLeaseLost) {
		t.Fatalf("stale lease = %v", err)
	}
	if run, _ := store.GetExecution(ctx, wfProjectA, "wfx_1"); run.State != model.ExecutionRunning {
		t.Errorf("a refused result changed the run: %s", run.State)
	}
	if err := finish(task.LeaseToken); err != nil {
		t.Errorf("held lease: %v", err)
	}
}

func checkRevisionsAreListedWithoutTheirSource(t *testing.T, store *Store) {
	seedDaily(t, store)
	revisions, err := store.ListRevisions(context.Background(), wfProjectA, "wf_1")
	if err != nil || len(revisions) != 1 || revisions[0].SourceYAML != "" || revisions[0].Checksum != "c1" {
		t.Errorf("revisions = %+v, %v", revisions, err)
	}
}
