//go:build integration

package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

// The two projects of the running case. A database id is never issued twice, so each case takes new ones.
var wfProjectA, wfProjectB string

// One database serves every case: a container each would cost minutes. Each
// case gets the two projects back empty, each owned by somebody else.
func TestWorkflowStore(t *testing.T) {
	store := testStore(t)
	cases := 0
	for _, run := range []func(*testing.T, *Store){
		checkWorkflowCreateReadAndRevise,
		checkWorkflowSlugIsUniquePerProjectUntilDeleted,
		checkWorkflowOfAnotherProjectIsNotFoundAndUntouched,
		checkWorkflowEnabledSwitch,
		checkWorkflowForAProjectThatDoesNotExistIsNotFound,
		checkWorkflowSourceIsBounded,
		checkWorkflowRowsGoWithTheProject,
		checkWorkflowChildRowsCannotCrossProjects,
		checkStartExecutionWritesTheRunItsTasksAndHistory,
		checkStartExecutionReturnsTheRunThatAlreadyTookTheKey,
		checkStartExecutionObeysTheAdmission,
		checkStartExecutionSerialisesConcurrencyDecisions,
		checkStartExecutionOfAnotherProjectsWorkflowIsNotFound,
		checkPromoteQueuedStartsTheChosenRuns,
		checkClaimTakesADueTaskOnceAndOpensItsAttempt,
		checkClaimLeavesFutureSkippedAndQueuedRuns,
		checkClaimTakesAtMostPerProjectFromEach,
		checkConcurrentClaimsNeverShareATask,
		checkHeartbeatExtendsOnlyTheHeldLease,
		checkExpiredLeasesAndOverdueExecutions,
		checkDecideAppliesTaskAndAttemptChanges,
		checkDecideRetryRefundAndExecutionEnd,
		checkDecideWritesNothingWhenTheDecisionFails,
		checkDecideKeepsTheEndOfAnOversizedLogTail,
		checkDecideAndClaimRunTogether,
		checkDecideWaitsForAClaimInFlight,
		checkListExecutionsFiltersAndScopes,
		checkRunRecordsOfAnotherProjectAreNotFound,
	} {
		cases++
		name := runtime.FuncForPC(reflect.ValueOf(run).Pointer()).Name()
		t.Run(name[strings.LastIndex(name, ".check")+len(".check"):], func(t *testing.T) {
			// The cascade takes every workflow row of the previous case.
			mustExec(t, store, `DELETE FROM database_instances WHERE project_id IN ($1, $2)`, wfProjectA, wfProjectB)
			wfProjectA, wfProjectB = fmt.Sprintf("wf-a-%d", cases), fmt.Sprintf("wf-b-%d", cases)
			seedProject(t, store, "wf-u-a", "wf-o-a", wfProjectA)
			seedProject(t, store, "wf-u-b", "wf-o-b", wfProjectB)
			run(t, store)
		})
	}
}

func seedWorkflow(t *testing.T, store *Store, project, id, slug string) model.Workflow {
	t.Helper()
	wf := model.Workflow{ID: id, ProjectID: project, Slug: slug, Name: "Daily", Enabled: true, CreatedBy: "u-1"}
	rev := model.Revision{SourceYAML: "id: " + slug, Compiled: json.RawMessage(`{"id":"x"}`), Checksum: "c1", CreatedBy: "u-1"}
	if err := store.CreateWorkflow(context.Background(), wf, rev); err != nil {
		t.Fatalf("create workflow %s: %v", id, err)
	}
	return wf
}

func wantNotFound(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("%s with another project's id = %v, want ErrNotFound", what, err)
	}
}

func checkWorkflowCreateReadAndRevise(t *testing.T, store *Store) {
	ctx := context.Background()
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")

	got, err := store.GetWorkflow(ctx, wfProjectA, "wf_1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Slug != "daily" || got.CurrentRevision != 1 || !got.Enabled || got.CreatedAt.IsZero() {
		t.Errorf("workflow = %+v", got)
	}
	number, err := store.AddRevision(ctx, wfProjectA, "wf_1", model.Revision{SourceYAML: "v2", Checksum: "c2", CreatedBy: "u-2"}, "Renamed")
	if err != nil || number != 2 {
		t.Fatalf("add revision = %d, %v; want 2", number, err)
	}
	got, _ = store.GetWorkflow(ctx, wfProjectA, "wf_1")
	if got.CurrentRevision != 2 || got.Name != "Renamed" {
		t.Errorf("after revise: %+v", got)
	}
	first, err := store.GetRevision(ctx, wfProjectA, "wf_1", 1)
	if err != nil || first.SourceYAML != "id: daily" || string(first.Compiled) != `{"id": "x"}` {
		t.Errorf("revision 1 = %+v, %v", first, err)
	}
	revisions, err := store.ListRevisions(ctx, wfProjectA, "wf_1")
	if err != nil || len(revisions) != 2 || revisions[0].Number != 2 {
		t.Errorf("revisions newest first = %+v, %v", revisions, err)
	}
}

func checkWorkflowSlugIsUniquePerProjectUntilDeleted(t *testing.T, store *Store) {
	ctx := context.Background()
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")

	err := store.CreateWorkflow(ctx, model.Workflow{ID: "wf_2", ProjectID: wfProjectA, Slug: "daily"}, model.Revision{SourceYAML: "x"})
	if !errors.Is(err, model.ErrSlugTaken) {
		t.Fatalf("same slug = %v, want ErrSlugTaken", err)
	}
	seedWorkflow(t, store, wfProjectB, "wf_3", "daily") // another project may use it
	if err := store.DeleteWorkflow(ctx, wfProjectA, "wf_1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	seedWorkflow(t, store, wfProjectA, "wf_4", "daily") // and a deleted one gives it back
	list, err := store.ListWorkflows(ctx, wfProjectA)
	if err != nil || len(list) != 1 || list[0].ID != "wf_4" {
		t.Errorf("list = %+v, %v; want only wf_4", list, err)
	}
	_, err = store.GetWorkflow(ctx, wfProjectA, "wf_1")
	wantNotFound(t, "get deleted", err)
}

func checkWorkflowOfAnotherProjectIsNotFoundAndUntouched(t *testing.T, store *Store) {
	ctx := context.Background()
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")

	_, err := store.GetWorkflow(ctx, wfProjectB, "wf_1")
	wantNotFound(t, "GetWorkflow", err)
	_, err = store.AddRevision(ctx, wfProjectB, "wf_1", model.Revision{SourceYAML: "evil"}, "evil")
	wantNotFound(t, "AddRevision", err)
	wantNotFound(t, "SetWorkflowEnabled", store.SetWorkflowEnabled(ctx, wfProjectB, "wf_1", false))
	wantNotFound(t, "DeleteWorkflow", store.DeleteWorkflow(ctx, wfProjectB, "wf_1"))
	_, err = store.GetRevision(ctx, wfProjectB, "wf_1", 1)
	wantNotFound(t, "GetRevision", err)
	_, err = store.ListRevisions(ctx, wfProjectB, "wf_1")
	wantNotFound(t, "ListRevisions", err)
	list, err := store.ListWorkflows(ctx, wfProjectB)
	if err != nil || len(list) != 0 {
		t.Errorf("project b lists %+v, %v", list, err)
	}
	got, err := store.GetWorkflow(ctx, wfProjectA, "wf_1")
	if err != nil || !got.Enabled || got.Name != "Daily" || got.CurrentRevision != 1 {
		t.Errorf("workflow changed by another project: %+v, %v", got, err)
	}
}

func checkWorkflowEnabledSwitch(t *testing.T, store *Store) {
	ctx := context.Background()
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")
	if err := store.SetWorkflowEnabled(ctx, wfProjectA, "wf_1", false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	got, _ := store.GetWorkflow(ctx, wfProjectA, "wf_1")
	if got.Enabled {
		t.Error("still enabled")
	}
}

func checkWorkflowForAProjectThatDoesNotExistIsNotFound(t *testing.T, store *Store) {
	err := store.CreateWorkflow(context.Background(), model.Workflow{ID: "wf_x", ProjectID: "nobody", Slug: "s"}, model.Revision{SourceYAML: "x"})
	wantNotFound(t, "create in a missing project", err)
}

func checkWorkflowSourceIsBounded(t *testing.T, store *Store) {
	wf := model.Workflow{ID: "wf_big", ProjectID: wfProjectA, Slug: "big"}
	err := store.CreateWorkflow(context.Background(), wf, model.Revision{SourceYAML: strings.Repeat("a", 256*1024+1)})
	if err == nil {
		t.Fatal("a source over 256 KiB was stored")
	}
}

// Deleting the database takes every workflow record with it.
func checkWorkflowRowsGoWithTheProject(t *testing.T, store *Store) {
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")
	startRun(t, store, wfProjectA, "wf_1", "wfx_1", "")
	claimOneTask(t, store)

	mustExec(t, store, `DELETE FROM database_instances WHERE project_id = $1`, wfProjectA)

	for _, table := range []string{"workflows", "workflow_revisions", "workflow_executions", "workflow_task_runs", "workflow_attempts", "workflow_state_history"} {
		var left int
		if err := store.db.QueryRow(`SELECT count(*) FROM `+table+` WHERE project_id = $1`, wfProjectA).Scan(&left); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if left != 0 {
			t.Errorf("%s keeps %d rows of a deleted project", table, left)
		}
	}
}

// A child row can never point into another project.
func checkWorkflowChildRowsCannotCrossProjects(t *testing.T, store *Store) {
	seedWorkflow(t, store, wfProjectA, "wf_1", "daily")
	_, err := store.db.Exec(`INSERT INTO workflow_executions (id, project_id, workflow_id, revision, state, trigger_kind)
		VALUES ('wfx_evil', $1, 'wf_1', 1, 'RUNNING', 'manual')`, wfProjectB)
	if err == nil {
		t.Fatal("project b holds an execution of project a's workflow")
	}
}
