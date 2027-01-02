package handler

import (
	"context"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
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
	var scheduled *domain.DatabaseInstance
	var err error
	if prefersRespondAsync(r) {
		// The stop before the grace period takes a backup; answer once it is recorded.
		scheduled, err = h.svc.ScheduleDeletionInBackground(r.Context(), projectID, opts)
	} else {
		var ended bool
		scheduled, ended, err = withinAnswerLimit(r, "deprovision", func(ctx context.Context) (*domain.DatabaseInstance, error) {
			return h.svc.ScheduleDeletion(ctx, projectID, opts)
		})
		if !ended {
			h.answerDeletionStillRunning(w, projectID, projectID, opts.DeleteBackups != nil && *opts.DeleteBackups)
			return
		}
	}
	if err != nil {
		log.Printf("tenant=%s action=deprovision status=failed err=%v", tenant, err)
		h.writeDeletionFailure(w, projectID, err)
		return
	}
	if scheduled != nil {
		log.Printf("tenant=%s action=deprovision status=scheduled", tenant)
		answer := map[string]interface{}{
			projectParam:     projectID,
			statusKey:        scheduled.Status,
			"deletionDueAt":  scheduled.DeletionDueAt,
			deleteBackupsKey: scheduled.DeletionDeleteBackups || (opts.DeleteBackups != nil && *opts.DeleteBackups),
		}
		if said := publicFailureMessage(scheduled.FailureReason); said != "" {
			answer[keyMessage] = said
		}
		writeJSONStatus(w, http.StatusAccepted, answer)
		return
	}
	log.Printf("tenant=%s action=deprovision status=ok", tenant)
	writeJSON(w, h.deleteResponse(shownID, inst))
}
