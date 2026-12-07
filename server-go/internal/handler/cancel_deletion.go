package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// CancelDeletion ends a project's deletion grace period (Owner).
func (h *ProvisioningHandler) CancelDeletion(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	err := h.svc.CancelDeletion(r.Context(), projectID)
	if err == nil {
		writeJSON(w, map[string]interface{}{projectParam: projectID, statusKey: domain.StatusPaused})
		return
	}
	writeCancelDeletionError(w, projectID, err)
}

// errAppsDatabaseDeleting answers a cancel refused because the project's own database is being deleted (EXC-946).
const errAppsDatabaseDeleting = "the project's own database is being deleted; this database stays scheduled and is deleted when due"

func writeCancelDeletionError(w http.ResponseWriter, projectID string, err error) {
	if writeIfPoolBusy(w, err) {
		return
	}
	var limitErr *service.RestoreProjectLimitError
	switch {
	case errors.Is(err, service.ErrProjectNotFound):
		httpError(w, errMemberProjectGone, http.StatusNotFound)
	case errors.As(err, &limitErr):
		httpError(w, limitErr.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrNotScheduledForDeletion), errors.Is(err, service.ErrProjectOperationRunning),
		errors.Is(err, storage.ErrProjectStatusChanged):
		httpError(w, safeError(err), http.StatusConflict)
	case errors.Is(err, storage.ErrProjectDeleting):
		httpError(w, errAppsDatabaseDeleting, http.StatusConflict)
	default:
		log.Printf("action=cancel_deletion project=%s status=failed err=%v", projectID, err)
		httpError(w, "cancelling the deletion did not complete; retry the request", http.StatusInternalServerError)
	}
}
