package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/workflow/engine"
	"github.com/excalibase/provisioning-poc/internal/workflow/model"
	"github.com/excalibase/provisioning-poc/internal/workflow/spec"
)

const (
	auditWorkflowCreate  = "project.workflow.create"
	auditWorkflowUpdate  = "project.workflow.update"
	auditWorkflowDelete  = "project.workflow.delete"
	auditWorkflowEnable  = "project.workflow.enable"
	auditWorkflowDisable = "project.workflow.disable"

	workflowIDParam = "workflowId"
)

// WorkflowStore is the slice of the platform store the workflow routes use.
type WorkflowStore interface {
	CreateWorkflow(ctx context.Context, wf model.Workflow, rev model.Revision) error
	AddRevision(ctx context.Context, projectID, workflowID string, rev model.Revision, name string) (int, error)
	GetWorkflow(ctx context.Context, projectID, workflowID string) (model.Workflow, error)
	ListWorkflows(ctx context.Context, projectID string) ([]model.Workflow, error)
	SetWorkflowEnabled(ctx context.Context, projectID, workflowID string, enabled bool) error
	DeleteWorkflow(ctx context.Context, projectID, workflowID string) error
	GetRevision(ctx context.Context, projectID, workflowID string, number int) (model.Revision, error)
	ListRevisions(ctx context.Context, projectID, workflowID string) ([]model.Revision, error)
	GetExecution(ctx context.Context, projectID, executionID string) (model.Execution, error)
	ListExecutions(ctx context.Context, projectID string, f model.ExecutionFilter) ([]model.Execution, error)
	ListTaskRuns(ctx context.Context, projectID, executionID string) ([]model.TaskRun, error)
	ListExecutionAttempts(ctx context.Context, projectID, executionID string) ([]model.Attempt, error)
	ListHistory(ctx context.Context, projectID, executionID string) ([]model.HistoryEntry, error)
}

// WorkflowRunner starts and ends runs; *engine.Engine is one.
type WorkflowRunner interface {
	Start(ctx context.Context, req engine.StartRequest) (model.Execution, bool, error)
	Kill(ctx context.Context, projectID, executionID, actor string) error
}

// WorkflowHandler serves a project's workflows and their runs (EXC-296). The
// project id is the only scope: the store answers another project's id as absent.
type WorkflowHandler struct {
	store  WorkflowStore
	runner WorkflowRunner
	audit  auditWriter
}

// NewWorkflowHandler serves the routes; with no store or runner they answer 503.
func NewWorkflowHandler(store WorkflowStore, runner WorkflowRunner, audit auditWriter) *WorkflowHandler {
	return &WorkflowHandler{store: store, runner: runner, audit: audit}
}

type workflowView struct {
	ID              string    `json:"id"`
	Slug            string    `json:"slug"`
	Name            string    `json:"name"`
	CurrentRevision int       `json:"currentRevision"`
	Enabled         bool      `json:"enabled"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type workflowDetail struct {
	workflowView
	Source string `json:"source"`
	// Definition is what the engine runs, as parsed from Source.
	Definition json.RawMessage `json:"definition,omitempty"`
}

type revisionView struct {
	Revision  int       `json:"revision"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
	Source    string    `json:"source"`
	// Definition is answered for one revision, not in the list.
	Definition json.RawMessage `json:"definition,omitempty"`
}

func viewOfWorkflow(w model.Workflow) workflowView {
	return workflowView{ID: w.ID, Slug: w.Slug, Name: w.Name, CurrentRevision: w.CurrentRevision,
		Enabled: w.Enabled, CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt}
}

func viewOfRevision(r model.Revision) revisionView {
	return revisionView{Revision: r.Number, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, Source: r.SourceYAML}
}

// ready answers the project of the path, failing closed while nothing is wired.
func (h *WorkflowHandler) ready(w http.ResponseWriter, r *http.Request) (string, bool) {
	projectID, ok := projectIDFromPath(w, r)
	if !ok {
		return "", false
	}
	// Workflows belong to a database, never to the container above it.
	if domain.IsContainerID(projectID) {
		httpError(w, errNotFound, http.StatusNotFound)
		return "", false
	}
	if h.store == nil || h.runner == nil {
		httpError(w, "workflows need the Postgres platform store", http.StatusServiceUnavailable)
		return "", false
	}
	return projectID, true
}

// fail answers a named failure; anything else is logged and answered opaquely.
func (h *WorkflowHandler) fail(w http.ResponseWriter, projectID string, err error) {
	var inputs *spec.InputError
	switch {
	case errors.Is(err, model.ErrNotFound):
		httpError(w, errNotFound, http.StatusNotFound)
	case errors.Is(err, model.ErrSlugTaken), errors.Is(err, model.ErrConcurrencyLimit), errors.Is(err, engine.ErrDisabled):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, engine.ErrNotServable):
		// The joined cause is internal.
		httpError(w, engine.ErrNotServable.Error(), http.StatusConflict)
	case errors.Is(err, engine.ErrBadRequest):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.As(err, &inputs):
		httpError(w, inputs.Error(), http.StatusBadRequest)
	default:
		if writeIfPoolBusy(w, err) || writeStoreOutage(w, err) {
			return
		}
		log.Printf("ERROR: workflows of %s: %v", safeLog(projectID), err)
		httpError(w, "the workflows could not be read or saved", http.StatusInternalServerError)
	}
}

// List answers the project's workflows.
func (h *WorkflowHandler) List(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	workflows, err := h.store.ListWorkflows(r.Context(), projectID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	views := make([]workflowView, len(workflows))
	for i, wf := range workflows {
		views[i] = viewOfWorkflow(wf)
	}
	writeJSON(w, map[string]any{"workflows": views})
}

// readSource reads {"source": "<yaml>"}; the route bounds the body.
func readSource(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		Source string `json:"source"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return "", false
	}
	if strings.TrimSpace(body.Source) == "" {
		httpError(w, "source is required", http.StatusBadRequest)
		return "", false
	}
	return body.Source, true
}

type workflowProblems struct {
	Valid    bool           `json:"valid"`
	Error    string         `json:"error,omitempty"`
	Problems []spec.Problem `json:"problems"`
}

func problemsOf(err error) workflowProblems {
	var problems spec.Problems
	if !errors.As(err, &problems) {
		problems = spec.Problems{{Message: err.Error()}}
	}
	return workflowProblems{Error: problems.Error(), Problems: problems}
}

type validTask struct {
	Key       string   `json:"key"`
	Type      string   `json:"type"`
	DependsOn []string `json:"dependsOn,omitempty"`
}

// Validate says whether a definition could be saved, and saves nothing.
func (h *WorkflowHandler) Validate(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.ready(w, r); !ok {
		return
	}
	source, ok := readSource(w, r)
	if !ok {
		return
	}
	def, err := engine.Validate([]byte(source))
	if err != nil {
		writeJSON(w, problemsOf(err))
		return
	}
	tasks := make([]validTask, len(def.Tasks))
	for i, t := range def.Tasks {
		tasks[i] = validTask{Key: t.Key, Type: t.Type, DependsOn: t.DependsOn}
	}
	writeJSON(w, map[string]any{"valid": true, "id": def.ID, "name": def.Name, "tasks": tasks, "inputs": def.Inputs})
}

// compile checks a definition and makes the revision that stores it. It has
// answered when it reports false.
func compile(w http.ResponseWriter, r *http.Request) (*spec.Definition, model.Revision, bool) {
	source, ok := readSource(w, r)
	if !ok {
		return nil, model.Revision{}, false
	}
	def, err := engine.Validate([]byte(source))
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, problemsOf(err))
		return nil, model.Revision{}, false
	}
	compiled, err := json.Marshal(def)
	if err != nil {
		httpError(w, "the workflow could not be stored", http.StatusBadRequest)
		return nil, model.Revision{}, false
	}
	sum := sha256.Sum256([]byte(source))
	return def, model.Revision{SourceYAML: source, Compiled: compiled, Checksum: hex.EncodeToString(sum[:]), CreatedBy: actorID(r)}, true
}

// Create saves a new workflow with its first revision.
func (h *WorkflowHandler) Create(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	def, rev, ok := compile(w, r)
	if !ok {
		return
	}
	wf := model.Workflow{ID: "wf_" + strings.ReplaceAll(uuid.NewString(), "-", ""), ProjectID: projectID,
		Slug: def.ID, Name: def.Name, Enabled: true, CreatedBy: actorID(r)}
	if err := h.store.CreateWorkflow(r.Context(), wf, rev); err != nil {
		h.fail(w, projectID, err)
		return
	}
	h.record(r, projectID, auditWorkflowCreate, wf.ID)
	h.answerWorkflow(w, r, projectID, wf.ID, http.StatusCreated)
}

// Update saves a new revision; the definition keeps the workflow's id.
func (h *WorkflowHandler) Update(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	workflowID := chi.URLParam(r, workflowIDParam)
	current, err := h.store.GetWorkflow(r.Context(), projectID, workflowID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	def, rev, ok := compile(w, r)
	if !ok {
		return
	}
	if def.ID != current.Slug {
		httpError(w, "the id of a saved workflow cannot change: keep id: "+current.Slug, http.StatusBadRequest)
		return
	}
	if _, err := h.store.AddRevision(r.Context(), projectID, workflowID, rev, def.Name); err != nil {
		h.fail(w, projectID, err)
		return
	}
	h.record(r, projectID, auditWorkflowUpdate, workflowID)
	h.answerWorkflow(w, r, projectID, workflowID, http.StatusOK)
}

// Get answers a workflow with its current definition.
func (h *WorkflowHandler) Get(w http.ResponseWriter, r *http.Request) {
	if projectID, ok := h.ready(w, r); ok {
		h.answerWorkflow(w, r, projectID, chi.URLParam(r, workflowIDParam), http.StatusOK)
	}
}

func (h *WorkflowHandler) answerWorkflow(w http.ResponseWriter, r *http.Request, projectID, workflowID string, status int) {
	wf, err := h.store.GetWorkflow(r.Context(), projectID, workflowID)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	rev, err := h.store.GetRevision(r.Context(), projectID, workflowID, wf.CurrentRevision)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	writeJSONStatus(w, status, workflowDetail{workflowView: viewOfWorkflow(wf), Source: rev.SourceYAML, Definition: rev.Compiled})
}

// Enable lets the workflow be run again.
func (h *WorkflowHandler) Enable(w http.ResponseWriter, r *http.Request) {
	h.setEnabled(w, r, true, auditWorkflowEnable)
}

// Disable refuses new runs; runs in flight finish.
func (h *WorkflowHandler) Disable(w http.ResponseWriter, r *http.Request) {
	h.setEnabled(w, r, false, auditWorkflowDisable)
}

func (h *WorkflowHandler) setEnabled(w http.ResponseWriter, r *http.Request, enabled bool, action string) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	workflowID := chi.URLParam(r, workflowIDParam)
	if err := h.store.SetWorkflowEnabled(r.Context(), projectID, workflowID, enabled); err != nil {
		h.fail(w, projectID, err)
		return
	}
	h.record(r, projectID, action, workflowID)
	h.answerWorkflow(w, r, projectID, workflowID, http.StatusOK)
}

// Delete disables the workflow, ends its runs and removes it. A run that cannot
// be ended stops the removal, so a retry finds the workflow still there.
func (h *WorkflowHandler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	workflowID := chi.URLParam(r, workflowIDParam)
	err := h.store.SetWorkflowEnabled(r.Context(), projectID, workflowID, false)
	if err == nil {
		err = h.endRuns(r, projectID, workflowID)
	}
	if err == nil {
		err = h.store.DeleteWorkflow(r.Context(), projectID, workflowID)
	}
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	h.record(r, projectID, auditWorkflowDelete, workflowID)
	writeJSON(w, map[string]any{"id": workflowID, statusDeleted: true})
}

// maxKillRounds bounds the pages of unfinished runs one delete ends.
const maxKillRounds = 50

func (h *WorkflowHandler) endRuns(r *http.Request, projectID, workflowID string) error {
	// Queued first, so that ending a running one does not start the next.
	for _, state := range []model.ExecutionState{model.ExecutionQueued, model.ExecutionRunning, model.ExecutionPaused} {
		filter := model.ExecutionFilter{WorkflowID: workflowID, State: state, Limit: 200}
		if err := h.endRunsOf(r, projectID, filter); err != nil {
			return err
		}
	}
	return nil
}

// endRunsOf kills the runs the filter finds, a page at a time.
func (h *WorkflowHandler) endRunsOf(r *http.Request, projectID string, filter model.ExecutionFilter) error {
	for range maxKillRounds {
		runs, err := h.store.ListExecutions(r.Context(), projectID, filter)
		if err != nil || len(runs) == 0 {
			return err
		}
		for _, run := range runs {
			if err := h.runner.Kill(r.Context(), projectID, run.ID, actorID(r)); err != nil {
				return err
			}
		}
	}
	return nil
}

// ListRevisions answers a workflow's revisions, newest first.
func (h *WorkflowHandler) ListRevisions(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	revisions, err := h.store.ListRevisions(r.Context(), projectID, chi.URLParam(r, workflowIDParam))
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	views := make([]revisionView, len(revisions))
	for i, rev := range revisions {
		views[i] = viewOfRevision(rev)
	}
	writeJSON(w, map[string]any{"revisions": views})
}

// GetRevision answers one revision.
func (h *WorkflowHandler) GetRevision(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.ready(w, r)
	if !ok {
		return
	}
	number, err := strconv.Atoi(chi.URLParam(r, "revision"))
	if err != nil {
		httpError(w, errNotFound, http.StatusNotFound)
		return
	}
	rev, err := h.store.GetRevision(r.Context(), projectID, chi.URLParam(r, workflowIDParam), number)
	if err != nil {
		h.fail(w, projectID, err)
		return
	}
	view := viewOfRevision(rev)
	view.Definition = rev.Compiled
	writeJSON(w, view)
}

func (h *WorkflowHandler) record(r *http.Request, projectID, action, id string) {
	if h.audit == nil {
		return
	}
	details, err := json.Marshal(map[string]string{"id": id})
	if err != nil {
		log.Printf(auditFailureFormat, action, safeLog(projectID), err)
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: action, Resource: auditResourceProject, ResourceID: projectID, ProjectID: projectID,
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, action, safeLog(projectID), err)
	}
}
