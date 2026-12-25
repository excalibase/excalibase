package handler

import (
	"bytes"
	"database/sql"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// cronSync is the deploy's open write to the project's job table.
type cronSync struct {
	tx     *sql.Tx
	commit func() error
}

// drop leaves the job table as it is, now and at commit.
func (s *cronSync) drop() {
	_ = rollbackCronSync(s.tx)
	s.tx, s.commit = nil, func() error { return nil }
}

// adoptReportedCrons makes fn and the job table follow what the runtime says the loaded module declares (EXC-1258).
// It answers the caller and returns false when this version must not be put live.
func (h *FunctionHandler) adoptReportedCrons(w http.ResponseWriter, r *http.Request, fn, previous *edgefn.Function, code string, report edgefn.CronReport, sync *cronSync) bool {
	projectID := fn.ProjectID
	if !report.Known {
		h.keepJobsOfAnOldRuntime(fn, previous, code, sync)
		return true
	}
	jobs, err := edgefn.ParseReportedCronJobs(report.Jobs)
	if err != nil {
		sync.drop()
		httpError(w, safeError(err), http.StatusBadRequest)
		return false
	}
	if bytes.Equal(jobs, fn.CronJobs) {
		return true
	}
	sync.drop()
	fn.CronJobs = jobs
	if !h.acceptCronJobs(w, projectID, fn) {
		return false
	}
	tx, commit, err := h.beginCronSync(r.Context(), projectID, fn.ID, fn.CronJobs)
	if err != nil {
		log.Printf("function %s/%s: cron sync: %v", safeLog(projectID), safeLog(fn.ID), err)
		msg, status := cronSyncFailure(err)
		httpError(w, msg, status)
		return false
	}
	sync.tx, sync.commit = tx, commit
	return true
}

// keepJobsOfAnOldRuntime handles a runtime that says nothing of jobs. When the code takes cronJobs from the library
// the platform does not know what it declares, so the jobs already there stay; that is for the operator to fix.
func (h *FunctionHandler) keepJobsOfAnOldRuntime(fn, previous *edgefn.Function, code string, sync *cronSync) {
	if fn.CronJobs != nil || !edgefn.ImportsCronJobs(code) {
		return
	}
	log.Printf("ERROR: function %s/%s declares cron jobs but its runtime does not report them: the runtime image is older than "+
		"this server (DENO_RUNTIME_IMAGE); its scheduled jobs were left as they were", safeLog(fn.ProjectID), safeLog(fn.ID))
	sync.drop()
	if previous != nil {
		fn.CronJobs = previous.CronJobs
	}
}
