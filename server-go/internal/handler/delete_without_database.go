package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// DeleteWithoutDatabase deletes a project whose one database is the placeholder of a project without one,
// the way DELETE /api/provision deletes a database. It answers false, having written nothing, for a project
// that holds a database or none at all.
func (h *ProvisioningHandler) DeleteWithoutDatabase(w http.ResponseWriter, r *http.Request, services []domain.ProjectService, choice storage.BackupChoice) bool {
	placeholderID, databases := "", 0
	for _, held := range services {
		if held.Kind == domain.ServiceDatabase {
			placeholderID, databases = held.ID, databases+1
		}
	}
	if databases != 1 {
		return false
	}
	row, err := h.svc.GetInstance(placeholderID)
	if err != nil {
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return true
	}
	if !row.NoDatabase {
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	body, err := decodeDeprovisionBody(r)
	if err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return true
	}
	if body.ConfirmDeleteBackups == nil && choice == storage.DeleteBackups {
		purge := true
		body.ConfirmDeleteBackups = &purge
	}
	h.delete(w, r, placeholderID, chi.URLParam(r, snapshotProjectParam), body)
	return true
}
