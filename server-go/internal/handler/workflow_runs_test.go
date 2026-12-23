package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
)

func (m *memoryWorkflows) GetExecution(_ context.Context, projectID, id string) (model.Execution, error) {
	execution, ok := m.executions[id]
	if !ok || execution.ProjectID != projectID {
		return model.Execution{}, model.ErrNotFound
	}
	return execution, nil
}

func (m *memoryWorkflows) ListExecutions(_ context.Context, projectID string, f model.ExecutionFilter) ([]model.Execution, error) {
	out := []model.Execution{}
	for _, e := range m.executions {
		if e.ProjectID != projectID || (f.WorkflowID != "" && e.WorkflowID != f.WorkflowID) ||
			(f.State != "" && e.State != f.State) || (f.TriggerKind != "" && e.TriggerKind != f.TriggerKind) ||
			(!f.Since.IsZero() && e.CreatedAt.Before(f.Since)) {
			continue
		}
		out = append(out, e)
	}
	return out, m.failWith
}

func (m *memoryWorkflows) ListTaskRuns(ctx context.Context, projectID, executionID string) ([]model.TaskRun, error) {
	if _, err := m.GetExecution(ctx, projectID, executionID); err != nil {
		return nil, err
	}
	return m.tasks[executionID], nil
}

func (m *memoryWorkflows) ListExecutionAttempts(ctx context.Context, projectID, executionID string) ([]model.Attempt, error) {
	if _, err := m.GetExecution(ctx, projectID, executionID); err != nil {
		return nil, err
	}
	return m.attempts, nil
}

func (m *memoryWorkflows) ListHistory(ctx context.Context, projectID, executionID string) ([]model.HistoryEntry, error) {
	if _, err := m.GetExecution(ctx, projectID, executionID); err != nil {
		return nil, err
	}
	return m.history, nil
}

func seededRun(t *testing.T) (*workflowAPI, string) {
	t.Helper()
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	api.store.executions["wfx_1"] = model.Execution{ID: "wfx_1", ProjectID: "pa", WorkflowID: id, Revision: 1, State: model.ExecutionFailed, TriggerKind: "manual"}
	api.store.tasks["wfx_1"] = []model.TaskRun{{ID: "wft_1", Key: "hello", Type: "log", State: model.TaskFailed, Attempts: 1, LeaseToken: "lease-secret", Error: "boom"}}
	api.store.attempts = []model.Attempt{{TaskRunID: "wft_1", Number: 1, State: model.AttemptFailed, Error: "boom", LogTail: "line one"}}
	api.store.history = []model.HistoryEntry{{To: "RUNNING", Actor: "u-1"}}
	return api, id
}

func TestWorkflowStartPassesInputsAndKey(t *testing.T) {
	api := newWorkflowAPI()
	id := api.create(t, "pa")
	w := api.call(http.MethodPost, "/pa/workflows/"+id+"/executions", `{"inputs":{"day":"x"}}`, "Idempotency-Key", "k-1")
	wantWorkflowStatus(t, "start", w, http.StatusCreated)
	got := api.runner.started[0]
	if got.ProjectID != "pa" || got.WorkflowID != id || got.TriggerKind != "manual" || got.IdempotencyKey != "k-1" || got.Inputs["day"] != "x" || got.StartedBy == "" {
		t.Errorf("start request = %+v", got)
	}
	api.runner.created = false
	wantWorkflowStatus(t, "same key", api.call(http.MethodPost, "/pa/workflows/"+id+"/executions", "", "Idempotency-Key", "k-1"), http.StatusOK)
	wantWorkflowStatus(t, "bad body", api.call(http.MethodPost, "/pa/workflows/"+id+"/executions", "{"), http.StatusBadRequest)
}

func TestWorkflowStartRefusalsKeepTheirReason(t *testing.T) {
	api := newWorkflowAPI()
	for name, tc := range map[string]struct {
		err    error
		status int
		says   string
	}{
		"disabled":     {engine.ErrDisabled, http.StatusConflict, "disabled"},
		"not servable": {errors.Join(engine.ErrNotServable, errors.New("internal cause")), http.StatusConflict, "cannot run workflows now"},
		"too large":    {engine.ErrBadRequest, http.StatusBadRequest, "too large"},
		"missing":      {model.ErrNotFound, http.StatusNotFound, "not found"},
		"limit":        {model.ErrConcurrencyLimit, http.StatusConflict, "concurrency limit"},
		"bad input":    {&spec.InputError{}, http.StatusBadRequest, "input"},
		"other":        {errors.New("pq: internal cause"), http.StatusInternalServerError, "could not"},
	} {
		api.runner.err = tc.err
		w := api.call(http.MethodPost, "/pa/workflows/wf_x/executions", "")
		wantWorkflowStatus(t, name, w, tc.status)
		if !strings.Contains(w.Body.String(), tc.says) || strings.Contains(w.Body.String(), "internal cause") {
			t.Errorf("%s answer = %s", name, w.Body.String())
		}
	}
}

func TestWorkflowRunsListFilters(t *testing.T) {
	api, id := seededRun(t)
	for query, want := range map[string]int{
		"": 1, "?workflowId=" + id: 1, "?workflowId=other": 0, "?state=FAILED": 1, "?state=SUCCESS": 0,
		"?trigger=manual": 1, "?since=2999-01-01T00:00:00Z": 0,
	} {
		w := api.call(http.MethodGet, "/pa/workflow-executions/"+query, "")
		var out struct{ Executions []struct{ ID string } }
		decodeInto(t, w, &out)
		if len(out.Executions) != want {
			t.Errorf("%q listed %d, want %d (%s)", query, len(out.Executions), want, w.Body.String())
		}
	}
	for _, bad := range []string{"?state=NOPE", "?since=yesterday", "?limit=x"} {
		wantWorkflowStatus(t, bad, api.call(http.MethodGet, "/pa/workflow-executions/"+bad, ""), http.StatusBadRequest)
	}
}

func TestWorkflowRunViewHasNoLeaseAndNoLogs(t *testing.T) {
	api, _ := seededRun(t)
	w := api.call(http.MethodGet, "/pa/workflow-executions/wfx_1", "")
	wantWorkflowStatus(t, "get run", w, http.StatusOK)
	body := w.Body.String()
	for _, secret := range []string{"lease-secret", "line one"} {
		if strings.Contains(body, secret) {
			t.Errorf("run view holds %q: %s", secret, body)
		}
	}
	for _, shown := range []string{`"key":"hello"`, `"attempts":[`, `"error":"boom"`, `"history":[`} {
		if !strings.Contains(body, shown) {
			t.Errorf("run view misses %s: %s", shown, body)
		}
	}
	logs := api.call(http.MethodGet, "/pa/workflow-executions/wfx_1/logs", "")
	wantWorkflowStatus(t, "logs", logs, http.StatusOK)
	if !strings.Contains(logs.Body.String(), "line one") || !strings.Contains(logs.Body.String(), `"taskKey":"hello"`) {
		t.Errorf("logs = %s", logs.Body.String())
	}
}

func TestWorkflowKillAndAnotherProjectsRunIs404(t *testing.T) {
	api, _ := seededRun(t)
	for name, w := range map[string]int{
		"get":  api.call(http.MethodGet, "/pb/workflow-executions/wfx_1", "").Code,
		"logs": api.call(http.MethodGet, "/pb/workflow-executions/wfx_1/logs", "").Code,
		"kill": api.call(http.MethodPost, "/pb/workflow-executions/wfx_1/kill", "").Code,
	} {
		if w != http.StatusNotFound {
			t.Errorf("%s from another project = %d", name, w)
		}
	}
	if len(api.runner.killed) != 0 {
		t.Fatalf("killed %v", api.runner.killed)
	}
	wantWorkflowStatus(t, "kill", api.call(http.MethodPost, "/pa/workflow-executions/wfx_1/kill", ""), http.StatusOK)
	if len(api.runner.killed) != 1 {
		t.Errorf("killed %v", api.runner.killed)
	}
}
