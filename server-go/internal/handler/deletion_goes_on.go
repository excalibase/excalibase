package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/service"
)

const deleteBackupsKey = "deleteBackups"

// writeDeletionFailure answers a DELETE that failed.
func (h *ProvisioningHandler) writeDeletionFailure(w http.ResponseWriter, projectID string, err error) {
	if !h.answeredDeletionContinues(w, projectID, err) {
		writeDeprovisionError(w, err)
	}
}

// goesOnWords is why a deletion is still going on, as the project says it.
func goesOnWords(reason string) string {
	if reason == service.DeletionWaitsForBackup {
		return reason
	}
	return service.DeletionContinuesNotice
}

// answeredDeletionContinues answers a DELETE that failed part way and that the platform finishes by itself.
func (h *ProvisioningHandler) answeredDeletionContinues(w http.ResponseWriter, projectID string, err error) bool {
	if !errors.Is(err, service.ErrDeletionContinues) {
		return false
	}
	inst, readErr := h.svc.GetInstance(projectID)
	if readErr != nil || inst == nil {
		return false
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]interface{}{
		projectParam:        projectID,
		statusKey:           inst.Status,
		"deletionContinues": true,
		deleteBackupsKey:    inst.DeletionDeleteBackups,
		keyMessage:          goesOnWords(inst.FailureReason),
	})
	return true
}
