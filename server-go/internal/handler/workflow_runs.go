package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
	"github.com/excalibase/provisioning-poc/internal/workflow/model"
)

const (
	auditWorkflowRun  = "project.workflow.run"
	auditWorkflowKill = "project.workflow.kill"

	executionIDParam     = "executionId"
	triggerManual        = "manual"
	headerIdempotencyKey = "Idempotency-Key"
	sinceParam           = "since"
)

type executionView struct {
	ID           string               `json:"id"`
	WorkflowID   string               `json:"workflowId"`
	Revision     int                  `json:"revision"`
	State        model.ExecutionState `json:"state"`
	Trigger      string               `json:"trigger"`
	StartedBy    string               `json:"startedBy"`
	ErrorSummary string               `json:"error,omitempty"`
	CreatedAt    time.Time            `json:"createdAt"`
	StartedAt    *time.Time           `json:"startedAt,omitempty"`
	EndedAt      *time.Time           `json:"endedAt,omitempty"`
}

func viewOfExecution(e model.Execution) executionView {
	return executionView{ID: e.ID, WorkflowID: e.WorkflowID, Revision: e.Revision, State: e.State, Trigger: e.TriggerKind,
		StartedBy: e.StartedBy, ErrorSummary: e.ErrorSummary, CreatedAt: e.CreatedAt, StartedAt: e.StartedAt, EndedAt: e.EndedAt}
}

type attemptView struct {
	Number    int        `json:"number"`
	State     string     `json:"state"`
	Error     string     `json:"error,omitempty"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// taskView leaves out the lease, which is the engine's own.
type taskView struct {
	ID           string          `json:"id"`
	Key          string          `json:"key"`
	Type         string          `json:"type"`
	ErrorHandler bool            `json:"errorHandler,omitempty"`
	State        model.TaskState `json:"state"`
	Reason       string          `json:"reason,omitempty"`
	Error        string          `json:"error,omitempty"`
	Outputs      json.RawMessage `json:"outputs,omitempty"`
	StartedAt    *time.Time      `json:"startedAt,omitempty"`
	EndedAt      *time.Time      `json:"endedAt,omitempty"`
	Attempts     []attemptView   `json:"attempts"`
}

type historyView struct {
	TaskRunID string    `json:"taskRunId,omitempty"`
	Attempt   int       `json:"attempt,omitempty"`
	From      string    `json:"from,omitempty"`
	To        string    `json:"to"`
	Reason    string    `json:"reason,omitempty"`
	Actor     string    `json:"actor"`
	At        time.Time `json:"at"`
}

// Start runs the workflow by hand.
func (h *WorkflowHandler) Start(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	var body struct {
		Inputs map[string]any `json:"inputs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	workflowID := chi.URLParam(r, workflowIDParam)
	execution, created, err := h.runner.Start(r.Context(), engine.StartRequest{
		ProjectID: projectID, WorkflowID: workflowID, TriggerKind: triggerManual, Inputs: body.Inputs,
		IdempotencyKey: r.Header.Get(headerIdempotencyKey), StartedBy: actorID(r),
	})
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
		h.record(r, projectID, auditWorkflowRun, execution.ID)
	}
	writeJSONStatus(w, status, viewOfExecution(execution))
}

var executionStates = []model.ExecutionState{model.ExecutionQueued, model.ExecutionRunning, model.ExecutionPaused,
	model.ExecutionKilling, model.ExecutionSuccess, model.ExecutionWarning, model.ExecutionFailed, model.ExecutionKilled}

// executionFilter reads the list's query; it reports false for a value it cannot read.
func executionFilter(r *http.Request) (model.ExecutionFilter, bool) {
	query := r.URL.Query()
	filter := model.ExecutionFilter{WorkflowID: query.Get(workflowIDParam), TriggerKind: query.Get("trigger"),
		State: model.ExecutionState(query.Get(stateParam))}
	if filter.State != "" && !slices.Contains(executionStates, filter.State) {
		return filter, false
	}
	for name, into := range map[string]*time.Time{sinceParam: &filter.Since, "until": &filter.Until} {
		if text := query.Get(name); text != "" {
			at, err := time.Parse(time.RFC3339, text)
			if err != nil {
				return filter, false
			}
			*into = at
		}
	}
	if text := query.Get(paramLimit); text != "" {
		limit, err := strconv.Atoi(text)
		if err != nil {
			return filter, false
		}
		filter.Limit = limit
	}
	return filter, true
}

// ListExecutions answers the project's runs, newest first.
func (h *WorkflowHandler) ListExecutions(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	filter, ok := executionFilter(r)
	if !ok {
		httpError(w, "state, since, until or limit is not valid", http.StatusBadRequest)
		return
	}
	executions, err := h.store.ListExecutions(r.Context(), projectID, filter)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	views := make([]executionView, len(executions))
	for i, e := range executions {
		views[i] = viewOfExecution(e)
	}
	writeJSON(w, map[string]any{"executions": views})
}

// runRecords are a run with its tasks and their tries.
type runRecords struct {
	execution model.Execution
	tasks     []model.TaskRun
	attempts  map[string][]model.Attempt
}

func (h *WorkflowHandler) runRecords(r *http.Request, projectID string) (runRecords, error) {
	var run runRecords
	executionID := chi.URLParam(r, executionIDParam)
	var err error
	if run.execution, err = h.store.GetExecution(r.Context(), projectID, executionID); err != nil {
		return run, err
	}
	if run.tasks, err = h.store.ListTaskRuns(r.Context(), projectID, executionID); err != nil {
		return run, err
	}
	attempts, err := h.store.ListExecutionAttempts(r.Context(), projectID, executionID)
	run.attempts = map[string][]model.Attempt{}
	for _, a := range attempts {
		run.attempts[a.TaskRunID] = append(run.attempts[a.TaskRunID], a)
	}
	return run, err
}

func viewOfTask(t model.TaskRun, attempts []model.Attempt) taskView {
	view := taskView{ID: t.ID, Key: t.Key, Type: t.Type, ErrorHandler: t.ErrorHandler, State: t.State, Reason: t.Reason,
		Error: t.Error, Outputs: t.Outputs, StartedAt: t.StartedAt, EndedAt: t.EndedAt, Attempts: []attemptView{}}
	for _, a := range attempts {
		view.Attempts = append(view.Attempts, attemptView{Number: a.Number, State: a.State, Error: a.Error, StartedAt: a.StartedAt, EndedAt: a.EndedAt})
	}
	return view
}

// GetExecution answers one run with its tasks, tries and history. Log tails are
// on the logs route.
func (h *WorkflowHandler) GetExecution(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	run, err := h.runRecords(r, projectID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	history, err := h.store.ListHistory(r.Context(), projectID, run.execution.ID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	tasks := make([]taskView, len(run.tasks))
	for i, t := range run.tasks {
		tasks[i] = viewOfTask(t, run.attempts[t.ID])
	}
	entries := make([]historyView, len(history))
	for i, e := range history {
		entries[i] = historyView{TaskRunID: e.TaskRunID, Attempt: e.AttemptNo, From: e.From, To: e.To, Reason: e.Reason, Actor: e.Actor, At: e.At}
	}
	writeJSON(w, map[string]any{"execution": viewOfExecution(run.execution), "inputs": json.RawMessage(orEmptyObject(run.execution.Inputs)),
		"tasks": tasks, "history": entries})
}

func orEmptyObject(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return []byte("{}")
	}
	return raw
}

type logView struct {
	TaskKey string `json:"taskKey"`
	Attempt int    `json:"attempt"`
	State   string `json:"state"`
	Log     string `json:"log"`
}

// Logs answers the masked log tail of every try of a run.
func (h *WorkflowHandler) Logs(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	run, err := h.runRecords(r, projectID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	logs := []logView{}
	for _, t := range run.tasks {
		for _, a := range run.attempts[t.ID] {
			logs = append(logs, logView{TaskKey: t.Key, Attempt: a.Number, State: a.State, Log: a.LogTail})
		}
	}
	writeJSON(w, map[string]any{"logs": logs})
}

// Kill ends a run.
func (h *WorkflowHandler) Kill(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	executionID := chi.URLParam(r, executionIDParam)
	if err := h.runner.Kill(r.Context(), projectID, executionID, actorID(r)); err != nil {
		h.fail(w, projectID, err)
		return
	}
	h.record(r, projectID, auditWorkflowKill, executionID)
	execution, err := h.store.GetExecution(r.Context(), projectID, executionID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	writeJSON(w, viewOfExecution(execution))
}
