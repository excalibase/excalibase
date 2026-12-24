package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// recentRuns is how many of a project's imports the list answers.
const recentRuns = 10

const (
	importKeySchema     = "schema"
	msgImportNotStarted = "the import could not start; try again"
)

// SetRuns sets where imports are recorded and how an interrupted one is checked.
func (h *TableImportHandler) SetRuns(store importrun.Store, probe importrun.Probe) {
	h.runs = importrun.NewRunner(store, probe, importFailure).WithLimit(importDeadline).OnLateOutcome(h.settledLate)
}

// Runs is the imports of this replica, for shutdown and the reaper.
func (h *TableImportHandler) Runs() *importrun.Runner { return h.runs }

// SetAnnouncer sets what is told that a load ended: a 202 answer comes before the table exists.
func (h *TableImportHandler) SetAnnouncer(announce func(ctx context.Context, projectID string)) {
	h.announce = announce
}

func importFailure(err error) importrun.Failure {
	status, known := importStatus(err)
	// A failure is what the run's record keeps: err prints our sentences, never the database's words.
	failure := importrun.Failure{Status: status, Message: importErrorMessage(err), Known: known}
	var rowErrs *tableimport.RowErrors
	if errors.As(err, &rowErrs) {
		failure.RowErrors = rowErrs.Errors
	}
	return failure
}

// importJob is one accepted import: what is read from the request before it may be gone.
type importJob struct {
	projectID, userID, ip string
	opts                  tableimport.Options
	opened                *openedSource
}

// Import validates the chosen options and loads the whole file. A load that outlasts the wait is answered 202 with
// its run, which goes on and is read back by id. A request dropped before that answer stops the load.
func (h *TableImportHandler) Import(w http.ResponseWriter, r *http.Request) {
	lim, ok := h.projectLimits(w, r)
	if !ok {
		return
	}
	lim = limitsFor(r, lim)
	release := h.acquire(w, r, lim.MaxBytes+multipartSlack)
	if release == nil {
		return
	}
	// done gives everything back; once the run has started it is the run's to call.
	done := release
	defer func() { done() }()
	opened, _, opts, err := h.openRequest(r, lim, true)
	if err != nil {
		writeImportError(w, err)
		return
	}
	// An import has its file in a spool of its own, so the received body goes before the load.
	_ = r.Body.Close()
	done = func() { opened.close(); release() }
	projectID := chi.URLParam(r, projectParam)
	unlock := h.lockAcrossReplicas(w, r, projectID)
	if unlock == nil {
		return
	}
	finish := func() { unlock(); opened.close(); release() }
	done = finish
	if h.refuseUnsettled(w, r, projectID, *opts) {
		return
	}

	job := importJob{projectID: projectID, ip: clientIP(r), opts: *opts, opened: opened}
	if user := auth.GetUser(r.Context()); user != nil {
		job.userID = user.ID
	}
	handle, err := h.runs.Start(r.Context(), importrun.Run{ProjectID: projectID, Schema: opts.Schema, Table: opts.Table, Mode: string(opts.Mode),
		UserID: job.userID, ClientIP: job.ip},
		h.load(context.WithoutCancel(r.Context()), job), finish)
	if err != nil {
		log.Printf("ERROR: import into %s: %v", safeLog(projectID), err)
		httpError(w, msgImportNotStarted, http.StatusServiceUnavailable)
		return
	}
	done = func() {
		// the run gives back what it holds when it ends.
	}
	h.answer(w, r, handle, *opts)
}

// refuseUnsettled answers an import into a table whose earlier import is not confirmed: its rows may be saved
// already, and running it again would add them twice. The caller holds the project's claim, so a RUNNING run here
// is one no work holds any more.
func (h *TableImportHandler) refuseUnsettled(w http.ResponseWriter, r *http.Request, projectID string, opts tableimport.Options) bool {
	unsettled, err := h.runs.Unsettled(r.Context(), projectID, opts.Schema, opts.Table)
	switch {
	case err != nil:
		log.Printf("ERROR: check earlier imports of %s: %v", safeLog(projectID), err)
		httpError(w, msgImportNotStarted, http.StatusServiceUnavailable)
	case unsettled:
		httpError(w, fmt.Sprintf("An earlier import into %s.%s is not confirmed yet: its rows may already be saved. Wait for its result, or check the table, before importing into it again.",
			opts.Schema, opts.Table), http.StatusConflict)
	default:
		return false
	}
	return true
}

// lateOutcomes is how an audit entry names what a run turned out to be.
var lateOutcomes = map[importrun.Status]string{importrun.Completed: "imported", importrun.Failed: sigKeyRefused, importrun.Unknown: "unknown"}

// settledLate corrects what the request could not know: it writes a new audit entry and, for rows that were saved,
// tells the data API of the schema change.
func (h *TableImportHandler) settledLate(ctx context.Context, run importrun.Run) {
	details := map[string]any{importKeySchema: run.Schema, auditResourceTable: run.Table, "mode": run.Mode, "run": run.ID,
		auditKeyOutcome: lateOutcomes[run.Status], "settled": "later"}
	if run.Error != "" {
		details["reason"] = run.Error
	}
	h.writeAudit(ctx, run.ProjectID, run.UserID, run.ClientIP, details)
	if run.Status == importrun.Completed && h.announce != nil {
		h.announce(ctx, run.ProjectID)
	}
}

// load is the work of a run. audited carries the request's values past its end.
func (h *TableImportHandler) load(audited context.Context, job importJob) importrun.Work {
	return func(ctx context.Context, hooks tableimport.Hooks) (tableimport.Result, error) {
		// Once the transaction is recorded, an error of no known kind does not say whether the rows were saved.
		begun, record := false, hooks.Begun
		hooks.Begun = func(ctx context.Context, txID string) error {
			err := record(ctx, txID)
			begun = err == nil
			return err
		}
		result, err := h.target.Load(ctx, job.projectID, job.opts, job.opened.src, job.opened.size, hooks)
		h.record(audited, job, hooks.RunID, begun, result, err)
		if err == nil && h.announce != nil {
			h.announce(audited, job.projectID)
		}
		return result, err
	}
}

func (h *TableImportHandler) answer(w http.ResponseWriter, r *http.Request, handle *importrun.Handle, opts tableimport.Options) {
	run, err, ended := handle.Await(r.Context(), prefersAsync(r))
	switch {
	case !ended:
		w.Header().Set(headerLocation, strings.TrimRight(r.URL.Path, "/")+"/runs/"+run.ID)
		writeJSONStatus(w, http.StatusAccepted, run.Public())
	case err != nil:
		writeImportError(w, err)
	default:
		imported := map[string]any{importKeySchema: opts.Schema, auditResourceTable: opts.Table, "mode": opts.Mode}
		// A load found committed after its answer was lost could not count.
		if run.Rows > 0 {
			imported["rows"] = run.Rows
		}
		writeJSONStatus(w, http.StatusCreated, imported)
	}
}

// ListRuns answers the project's newest imports, so a reloaded page finds the one still running.
func (h *TableImportHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	runs, err := h.runs.Recent(r.Context(), projectID, recentRuns)
	if err != nil {
		log.Printf("ERROR: list imports of %s: %v", safeLog(projectID), err)
		httpError(w, "the imports could not be read", http.StatusInternalServerError)
		return
	}
	for i := range runs {
		runs[i] = runs[i].Public()
	}
	writeJSON(w, runs)
}

// GetRun answers one import. An id the project does not hold, and one that is another project's, answer the same 404.
func (h *TableImportHandler) GetRun(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	run, err := h.runs.Get(r.Context(), projectID, chi.URLParam(r, "runId"))
	if err != nil {
		log.Printf("ERROR: read an import of %s: %v", safeLog(projectID), err)
		httpError(w, "the import could not be read", http.StatusInternalServerError)
		return
	}
	if run == nil {
		httpError(w, "import not found", http.StatusNotFound)
		return
	}
	writeJSON(w, run.Public())
}

func (h *TableImportHandler) record(ctx context.Context, job importJob, runID string, begun bool, result tableimport.Result, loadErr error) {
	details := map[string]any{
		"run": runID, importKeySchema: job.opts.Schema, auditResourceTable: job.opts.Table, "mode": job.opts.Mode, "format": job.opened.format,
		"source": job.opened.origin, "rows": result.Rows, auditKeyOutcome: "imported",
	}
	if loadErr != nil {
		details[auditKeyOutcome] = sigKeyRefused
		if failure := importFailure(loadErr); begun && !failure.Known {
			details[auditKeyOutcome] = "unconfirmed"
		}
		details["reason"] = importErrorMessage(loadErr)
	}
	h.writeAudit(ctx, job.projectID, job.userID, job.ip, details)
}

func (h *TableImportHandler) writeAudit(ctx context.Context, projectID, userID, ip string, details map[string]any) {
	if h.audit == nil {
		return
	}
	encoded, _ := json.Marshal(details)
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: auditActionTableImport, Resource: auditResourceTable, ResourceID: projectID,
		Details: string(encoded), IPAddress: ip, Timestamp: &now, UserID: userID,
	}
	ctx, cancel := context.WithTimeout(ctx, importLockTimeout)
	defer cancel()
	if err := h.audit.LogAudit(ctx, entry); err != nil {
		log.Printf(auditFailureFormat, auditActionTableImport, safeLog(projectID), err)
	}
}
