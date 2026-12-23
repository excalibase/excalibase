package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/service"
)

const deleteBackupsKey = "deleteBackups"

// writeDeletionFailure answers a DELETE that failed.
func (h *ProvisioningHandler) writeDeletionFailure(w http.ResponseWriter, projectID, shownID string, err error) {
	if !h.answeredDeletionContinues(w, projectID, shownID, err) {
		writeDeprovisionError(w, err)
	}
}

// answeredDeletionContinues answers a DELETE that failed part way and that the platform finishes by itself.
func (h *ProvisioningHandler) answeredDeletionContinues(w http.ResponseWriter, projectID, shownID string, err error) bool {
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
		"message":           service.DeletionContinuesNotice,
	})
	return true
}
