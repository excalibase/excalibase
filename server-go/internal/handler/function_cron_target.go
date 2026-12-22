package handler

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"unicode/utf8"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
)

// quotedNameRunes bounds how much of a caller's name a refusal repeats.
const quotedNameRunes = 40

func shortName(name string) string {
	runes := []rune(name)
	if len(runes) <= quotedNameRunes {
		return name
	}
	return string(runes[:quotedNameRunes]) + "..."
}

// acceptCronJobs answers the refusal and reports false when the deploy must not
// go on. It runs before the schema is applied, so a refused deploy changes nothing.
func (h *FunctionHandler) acceptCronJobs(w http.ResponseWriter, projectID string, fn *edgefn.Function) bool {
	refusal, err := h.cronJobsRefusal(projectID, fn.ID, fn.CronJobs)
	if err != nil {
		log.Printf("function %s/%s: check cron jobs: %v", projectID, fn.ID, err)
		httpError(w, "could not check the cron jobs; try again in a moment", http.StatusInternalServerError)
		return false
	}
	if refusal != "" {
		httpError(w, refusal, http.StatusBadRequest)
		return false
	}
	return true
}

// cronJobsRefusal says why a deploy's cron jobs would never run, or "" when
// they all can: the scheduler's sweep skips such a job without telling the
// caller. An error means the answer is unknown, not that the job is refused.
func (h *FunctionHandler) cronJobsRefusal(projectID, functionID string, cronJobs json.RawMessage) (string, error) {
	if !declaresCronJobs(cronJobs) {
		return "", nil
	}
	var rows []scheduler.CronJobRow
	if err := json.Unmarshal(cronJobs, &rows); err != nil {
		return "", fmt.Errorf("parse cron registry: %w", err)
	}
	for _, row := range rows {
		refusal, err := h.cronJobRefusal(projectID, functionID, row)
		if err != nil || refusal != "" {
			return refusal, err
		}
	}
	return "", nil
}

func (h *FunctionHandler) cronJobRefusal(projectID, functionID string, row scheduler.CronJobRow) (string, error) {
	job, module, export := shortName(row.Name), row.FnRef.ModuleName, row.FnRef.ExportName
	if length := utf8.RuneCountInString(row.Name); length > scheduler.MaxCronNameLen {
		return fmt.Sprintf("cron job %q has a name of %d characters; the limit is %d",
			job, length, scheduler.MaxCronNameLen), nil
	}
	if !scheduler.ValidExport(export) {
		return fmt.Sprintf("cron job %q runs export %q of function %q, which is not a valid export name",
			job, shortName(export), shortName(module)), nil
	}
	deployed, err := h.cronModuleDeployed(projectID, functionID, module)
	if err != nil || deployed {
		return "", err
	}
	return fmt.Sprintf("cron job %q runs function %q, which is not deployed in this project; "+
		"deploy it first or point the job at this function", job, shortName(module)), nil
}

// cronModuleDeployed reports whether the sweep will find module once this
// deploy of functionID has landed.
func (h *FunctionHandler) cronModuleDeployed(projectID, functionID, module string) (bool, error) {
	// A name the sweep or the store would not take cannot be a deployed function.
	if !scheduler.ValidModule(module) || edgefn.ValidateID(module) != nil {
		return false, nil
	}
	if module == functionID {
		return true, nil
	}
	return storeRegistry{store: h.store}.HasFunction(projectID, module)
}
