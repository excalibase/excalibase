//go:build integration && wfreview

// Unfinished tests for the review of the workflow tables: the fixes they ask for are not written yet.
// The wfreview tag keeps them out of every run until then.

package postgres

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-296: with the flag off the workflow tables, however full, cost nothing to
// what already runs: removing a database, creating one and the periodic jobs
// read none of their rows, and take the plans and the time they take without them.
func TestWorkflowTablesCostNothingWhileWorkflowsAreOff(t *testing.T) {
	store := testStore(t)
	// One backend, so that its table statistics can be flushed and read.
	store.db.SetMaxOpenConns(1)
	seedProject(t, store, "fp-u", "fp-o", "fp-filled-0")
	fillWorkflowTables(t, store)

	before := workflowRowsRead(t, store)
	full := exerciseExistingWork(t, store, "full")
	if read := workflowRowsRead(t, store) - before; read != 0 {
		t.Errorf("existing work read %d rows of the workflow tables", read)
	}

	mustExec(t, store, `DROP TABLE workflow_state_history, workflow_attempts, workflow_task_runs, workflow_executions, workflow_revisions, workflows`)
	without := exerciseExistingWork(t, store, "bare")
	if full.plans != without.plans {
		t.Errorf("plans differ:\n%s\n--- without the tables:\n%s", full.plans, without.plans)
	}
	// Wide on purpose: this machine's noise, not a full scan, which the row count above catches.
	if limit := without.median*3 + 20*time.Millisecond; full.median > limit {
		t.Errorf("median %v with the tables full, %v without them", full.median, without.median)
	}
}

func fillWorkflowTables(t *testing.T, store *Store) {
	t.Helper()
	for i := range 20 {
		project := fmt.Sprintf("fp-filled-%d", i)
		if i > 0 {
			seedProject(t, store, "fp-u", "fp-o", project)
		}
		mustExec(t, store, `INSERT INTO workflows (id, project_id, slug, current_revision) VALUES ('wf_' || $1::text, $1, 'daily', 1)`, project)
		mustExec(t, store, `INSERT INTO workflow_revisions (project_id, workflow_id, revision, source_yaml) VALUES ($1, 'wf_' || $1::text, 1, 'id: daily')`, project)
		mustExec(t, store, `INSERT INTO workflow_executions (id, project_id, workflow_id, revision, state, trigger_kind, ended_at)
			SELECT $1::text || '_e' || n, $1, 'wf_' || $1::text, 1, 'SUCCESS', 'manual', NOW() FROM generate_series(1, 500) n`, project)
		mustExec(t, store, `INSERT INTO workflow_task_runs (id, project_id, execution_id, task_key, task_type, state)
			SELECT e.id || '_t' || n, e.project_id, e.id, 't' || n, 'log', 'SUCCESS' FROM workflow_executions e, generate_series(1, 2) n WHERE e.project_id = $1`, project)
		mustExec(t, store, `INSERT INTO workflow_attempts (project_id, task_run_id, attempt_no, state)
			SELECT project_id, id, 1, 'SUCCESS' FROM workflow_task_runs WHERE project_id = $1`, project)
		mustExec(t, store, `INSERT INTO workflow_state_history (project_id, execution_id, to_state, actor)
			SELECT e.project_id, e.id, 'SUCCESS', 'system' FROM workflow_executions e, generate_series(1, 6) n WHERE e.project_id = $1`, project)
	}
	mustExec(t, store, `ANALYZE`)
}

// workflowRowsRead is how many rows of the workflow tables any query has read.
func workflowRowsRead(t *testing.T, store *Store) (read int64) {
	t.Helper()
	mustExec(t, store, `SELECT pg_stat_force_next_flush()`)
	mustExec(t, store, `SELECT pg_stat_clear_snapshot()`)
	if err := store.db.QueryRow(`SELECT COALESCE(SUM(seq_tup_read + COALESCE(idx_tup_fetch, 0)), 0)::bigint FROM pg_stat_user_tables WHERE relname LIKE 'workflow%'`).Scan(&read); err != nil {
		t.Fatal(err)
	}
	return read
}

type existingWork struct {
	plans  string
	median time.Duration
}

// exerciseExistingWork creates and removes databases and runs the periodic jobs.
func exerciseExistingWork(t *testing.T, store *Store, label string) existingWork {
	t.Helper()
	ctx := context.Background()
	var took []time.Duration
	for i := range 15 {
		project := fmt.Sprintf("fp-%s-%d", label, i)
		started := time.Now()
		if err := store.Create(&domain.DatabaseInstance{ProjectID: project, OrgID: "fp-o", ProjectName: project,
			Namespace: "ns-" + project, Status: "ACTIVE", StorageSize: "1Gi"}); err != nil {
			t.Fatalf("create: %v", err)
		}
		if err := store.Delete(project); err != nil {
			t.Fatalf("delete: %v", err)
		}
		runPeriodicJobs(ctx, t, store)
		took = append(took, time.Since(started))
	}
	slices.Sort(took)
	return existingWork{plans: instancePlans(t, store), median: took[len(took)/2]}
}

func runPeriodicJobs(ctx context.Context, t *testing.T, store *Store) {
	t.Helper()
	now := time.Now()
	_, dueErr := store.ClaimDueWork(ctx, "fp", now, time.Minute, 10, []string{"backup"})
	_, containersErr := store.DueNativeContainers(ctx, now)
	_, backupsErr := store.DueRetainedBackups(now)
	_, serviceErr := store.DueRetainedServiceBackups(ctx, 10)
	_, drainsErr := store.DueLogDrains(ctx, now, 10)
	_, deletionsErr := store.ClaimDueProjectLogDeletions(ctx, now, time.Minute, 10)
	_, revokesErr := store.ClaimSDKKeyRevokes(ctx, now, 10)
	for _, err := range []error{dueErr, containersErr, backupsErr, serviceErr, drainsErr, deletionsErr, revokesErr} {
		if err != nil {
			t.Fatalf("periodic job: %v", err)
		}
	}
}

func instancePlans(t *testing.T, store *Store) string {
	t.Helper()
	var plan []string
	for _, statement := range []string{
		`DELETE FROM database_instances WHERE project_id = 'fp-none'`,
		`SELECT project_id FROM database_instances WHERE project_id = 'fp-none' FOR UPDATE`,
	} {
		rows, err := store.db.Query(`EXPLAIN (COSTS OFF) ` + statement)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return strings.Join(plan, "\n")
}
