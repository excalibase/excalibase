package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/backfill"
)

const (
	maxBackfillSQL      = 64 * 1024
	defaultBatchSize    = 1000
	maxBatchSize        = 100000
	maxPauseMillis      = 60000
	backfillJobParam    = "jobId"
	projectParam        = "projectId"
	defaultSchemaName   = "public"
	backfillBodyInvalid = "invalid request body"
)

// BackfillHandler runs an UPDATE over a table in key-range batches (EXC-935).
// Every job is read through its project, so one project never reaches another's.
type BackfillHandler struct {
	schema  *SchemaHandler
	manager *backfill.Manager
	jobs    backfill.JobStore
	timeout time.Duration
}

// NewBackfillHandler runs backfills against the projects schema reaches;
// lockTimeout bounds each batch's wait for a lock.
func NewBackfillHandler(schema *SchemaHandler, jobs backfill.JobStore, lockTimeout time.Duration) *BackfillHandler {
	return &BackfillHandler{schema: schema, jobs: jobs, timeout: lockTimeout}
}

// UseManager attaches the manager; it needs a target factory from this handler.
func (h *BackfillHandler) UseManager(manager *backfill.Manager) {
	h.manager = manager
	h.schema.onProjectStopped = manager.StopProject
}

// Target opens a job's project database for each batch.
func (h *BackfillHandler) Target(job backfill.Job) backfill.Target {
	return backfill.SQLTarget{Plan: job.Plan, LockTimeout: h.timeout, Open: func(ctx context.Context) (*sql.DB, error) {
		if job.Dialect == backfill.MySQL {
			return h.schema.pools.OpenMySQL(ctx, job.ProjectID, false)
		}
		return h.schema.pools.Open(ctx, job.ProjectID)
	}}
}

type startBackfill struct {
	SQL       string `json:"sql"`
	BatchSize int    `json:"batchSize"`
	PauseMs   int    `json:"pauseMs"`
}

// BackfillView is a job as the API shows it.
type BackfillView struct {
	ID            string   `json:"id"`
	Schema        string   `json:"schema,omitempty"`
	Table         string   `json:"table"`
	SQL           string   `json:"sql"`
	Status        string   `json:"status"`
	Message       string   `json:"message,omitempty"`
	RowsDone      int64    `json:"rowsDone"`
	Batches       int      `json:"batches"`
	Progress      *float64 `json:"progress"`
	BatchSize     int      `json:"batchSize"`
	PauseMs       int64    `json:"pauseMs"`
	StopRequested bool     `json:"stopRequested"`
	CreatedAt     string   `json:"createdAt"`
	UpdatedAt     string   `json:"updatedAt"`
}

func backfillViewOf(job backfill.Job) BackfillView {
	view := BackfillView{ID: job.ID, Schema: job.Plan.Statement.Schema, Table: job.Plan.Statement.Table, SQL: job.Statement,
		Status: job.Progress.Status, Message: job.Progress.Message, RowsDone: job.Progress.Rows, Batches: job.Progress.Batches,
		BatchSize: job.Plan.BatchSize, PauseMs: job.Pause.Milliseconds(), StopRequested: job.StopRequested,
		CreatedAt: job.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: job.UpdatedAt.UTC().Format(time.RFC3339)}
	if fraction := job.Progress.Fraction(); fraction >= 0 {
		if job.Progress.Status == backfill.StatusDone {
			fraction = 1
		}
		view.Progress = &fraction
	}
	return view
}

// Start is POST /backfills: it checks the UPDATE and the table's key, then
// runs it in the background and answers 202 with the job.
func (h *BackfillHandler) Start(w http.ResponseWriter, r *http.Request) {
	var body startBackfill
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, backfillBodyInvalid, http.StatusBadRequest)
		return
	}
	job, err := h.plan(r, body)
	if err != nil {
		h.fail(w, err)
		return
	}
	created, err := h.manager.Start(r.Context(), job)
	if err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, backfillViewOf(created))
}

// plan turns a request into a job after the checks that need the project's
// database: the table has one primary key column of a type that can be walked.
func (h *BackfillHandler) plan(r *http.Request, body startBackfill) (backfill.Job, error) {
	if strings.TrimSpace(body.SQL) == "" || len(body.SQL) > maxBackfillSQL {
		return backfill.Job{}, badBackfill("sql is required and must be under 64 KB")
	}
	size, pause, err := limits(body)
	if err != nil {
		return backfill.Job{}, err
	}
	projectID := chi.URLParam(r, projectParam)
	mysql, err := h.schema.isMySQL(projectID)
	if err != nil {
		return backfill.Job{}, projectDBFailure{err}
	}
	dialect := backfill.Postgres
	if mysql {
		dialect = backfill.MySQL
	}
	statement, err := backfill.ParseUpdate(body.SQL, dialect)
	if err != nil {
		return backfill.Job{}, badBackfill(err.Error())
	}
	if mysql && statement.Schema == defaultSchemaName {
		statement.Schema = "" // the catalogue reads public as the current database; the batch must not
	}
	if statement.Schema == "" && !mysql {
		statement.Schema = defaultSchemaName
	}
	key, err := h.keyOf(r, dialect, statement)
	if err != nil {
		return backfill.Job{}, err
	}
	plan := backfill.Plan{Dialect: dialect, Statement: statement, Key: key, BatchSize: size}
	if err := plan.Validate(); err != nil {
		return backfill.Job{}, badBackfill(err.Error())
	}
	return backfill.Job{ProjectID: projectID, Dialect: dialect, Plan: plan, Statement: body.SQL, Pause: pause, CreatedBy: userID(r)}, nil
}

func limits(body startBackfill) (int, time.Duration, error) {
	size := body.BatchSize
	if size == 0 {
		size = defaultBatchSize
	}
	if size < 1 || size > maxBatchSize || body.PauseMs < 0 || body.PauseMs > maxPauseMillis {
		return 0, 0, badBackfill("batchSize must be 1 to 100000 and pauseMs 0 to 60000")
	}
	return size, time.Duration(body.PauseMs) * time.Millisecond, nil
}

// keyOf is the table's single primary key column, refusing a table without
// one, a composite key and a key type whose order is not exact.
func (h *BackfillHandler) keyOf(r *http.Request, dialect backfill.Dialect, statement backfill.Statement) (string, error) {
	catalog, db, err := h.schema.catalogFor(r, false)
	if err != nil {
		return "", projectDBFailure{err}
	}
	schemaName := statement.Schema
	if schemaName == "" {
		schemaName = defaultSchemaName
	}
	columns, err := catalog.GetColumns(r.Context(), db, schemaName, statement.Table)
	if err != nil {
		return "", projectDBFailure{err}
	}
	var keys []string
	var keyType string
	for _, column := range columns {
		if column.PrimaryKey {
			keys, keyType = append(keys, column.Name), column.DataType
		}
	}
	switch {
	case len(columns) == 0:
		return "", badBackfill("table " + statement.Table + " was not found")
	case len(keys) != 1:
		return "", badBackfill("the table needs a single-column primary key to be backfilled in batches")
	case !backfill.KeyTypeOK(dialect, keyType):
		return "", badBackfill("the primary key " + keys[0] + " is " + keyType + "; only integer and uuid keys can be walked in batches")
	}
	return keys[0], nil
}

// List is GET /backfills.
func (h *BackfillHandler) List(w http.ResponseWriter, r *http.Request) {
	jobs, err := h.jobs.List(r.Context(), chi.URLParam(r, projectParam))
	if err != nil {
		h.fail(w, err)
		return
	}
	views := make([]BackfillView, 0, len(jobs))
	for _, job := range jobs {
		views = append(views, backfillViewOf(job))
	}
	writeJSON(w, views)
}

// Get is GET /backfills/{jobId}.
func (h *BackfillHandler) Get(w http.ResponseWriter, r *http.Request) {
	job, err := h.jobs.Get(r.Context(), chi.URLParam(r, projectParam), chi.URLParam(r, backfillJobParam))
	if err != nil {
		h.fail(w, err)
		return
	}
	writeJSON(w, backfillViewOf(job))
}

// Stop is POST /backfills/{jobId}/stop: the job ends after its current batch.
func (h *BackfillHandler) Stop(w http.ResponseWriter, r *http.Request) {
	if err := h.manager.Stop(r.Context(), chi.URLParam(r, projectParam), chi.URLParam(r, backfillJobParam)); err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, map[string]string{statusKey: "stopping"})
}

// Resume is POST /backfills/{jobId}/continue: a stopped or failed job goes on
// from its last committed batch.
func (h *BackfillHandler) Resume(w http.ResponseWriter, r *http.Request) {
	job, err := h.manager.Resume(r.Context(), chi.URLParam(r, projectParam), chi.URLParam(r, backfillJobParam))
	if err != nil {
		h.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	writeJSON(w, backfillViewOf(job))
}

type backfillRefusal string

func (e backfillRefusal) Error() string { return string(e) }

func badBackfill(message string) error { return backfillRefusal(message) }

// projectDBFailure is an error from reaching the project's own database.
type projectDBFailure struct{ error }

func (e projectDBFailure) Unwrap() error { return e.error }

// fail maps a backfill error to a response; internal detail never reaches the caller.
func (h *BackfillHandler) fail(w http.ResponseWriter, err error) {
	var refusal backfillRefusal
	var projectFailure projectDBFailure
	switch {
	case errors.As(err, &projectFailure):
		h.schema.handleDBError(w, projectFailure.error)
	case errors.As(err, &refusal):
		httpError(w, refusal.Error(), http.StatusBadRequest)
	case errors.Is(err, backfill.ErrJobNotFound):
		httpError(w, "backfill not found", http.StatusNotFound)
	case errors.Is(err, backfill.ErrJobActive), errors.Is(err, backfill.ErrNotResumable), errors.Is(err, backfill.ErrStatementRefused):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, backfill.ErrTooMany):
		httpError(w, err.Error(), http.StatusTooManyRequests)
	default:
		httpError(w, "the backfill could not be saved or read", http.StatusInternalServerError)
	}
}

func userID(r *http.Request) string {
	if user := auth.GetUser(r.Context()); user != nil {
		return user.ID
	}
	return ""
}
