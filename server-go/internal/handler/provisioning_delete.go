package handler

import (
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

func (h *ProvisioningHandler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, snapshotProjectParam)
	body, err := decodeDeprovisionBody(r)
	if err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	h.delete(w, r, projectID, projectID, body)
}

// delete deletes the database row projectID for a caller who named it shownID: the id delete now wants typed
// and the answer of a finished delete carries. A scheduled delete answers projectID, the id its cancel takes.
func (h *ProvisioningHandler) delete(w http.ResponseWriter, r *http.Request, projectID, shownID string, body deprovisionBody) {
	tenant, _ := custommw.TenantIDFromContext(r.Context())
	opts := body.options()
	if body.DeleteNow != nil && *body.DeleteNow {
		h.deleteNow(w, r, projectID, shownID, body, opts)
		return
	}
	log.Printf("tenant=%s action=deprovision path=%s backups=%s", safeLog(tenant), safeLog(r.URL.Path), backupDisposition(opts))
	// Read the row before it is removed: its backups, if the deletion is not
	// purging them, outlive the only record that names them.
	inst, _ := h.svc.GetInstance(projectID)
	schedule := h.svc.ScheduleDeletion
	if prefersRespondAsync(r) {
		// The stop before the grace period takes a backup; answer once it is recorded.
		schedule = h.svc.ScheduleDeletionInBackground
	}
	scheduled, err := schedule(r.Context(), projectID, opts)
	if err != nil {
		log.Printf("tenant=%s action=deprovision status=failed err=%v", tenant, err)
		h.writeDeletionFailure(w, projectID, shownID, err)
		return
	}
	if scheduled != nil {
		log.Printf("tenant=%s action=deprovision status=scheduled", tenant)
		writeJSONStatus(w, http.StatusAccepted, map[string]interface{}{
			projectParam:     projectID,
			statusKey:        scheduled.Status,
			"deletionDueAt":  scheduled.DeletionDueAt,
			deleteBackupsKey: scheduled.DeletionDeleteBackups || (opts.DeleteBackups != nil && *opts.DeleteBackups),
		})
		return
	}
	log.Printf("tenant=%s action=deprovision status=ok", tenant)
	writeJSON(w, h.deleteResponse(shownID, inst))
}
