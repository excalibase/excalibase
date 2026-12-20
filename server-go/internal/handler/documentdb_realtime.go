package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// documentDBRealtimeRequest is the explicit step's body. A single host's
// database may need one restart to decode logically; it happens only with
// confirmRestart, and is refused, naming the restart, without it.
type documentDBRealtimeRequest struct {
	ConfirmRestart bool `json:"confirmRestart"`
}

// EnableDocumentDBRealtime sets an existing DocumentDB project up for
// realtime (EXC-929): POST /api/provision/{projectId}/documentdb/realtime.
func (h *ProvisioningHandler) EnableDocumentDBRealtime(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, snapshotProjectParam)
	var request documentDBRealtimeRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		httpError(w, "the body must be {\"confirmRestart\": true|false}", http.StatusBadRequest)
		return
	}
	result, err := h.svc.EnableDocumentDBRealtime(r.Context(), projectID, request.ConfirmRestart)
	if err != nil {
		status := documentDBRealtimeStatus(err)
		if status >= http.StatusInternalServerError {
			log.Printf("ERROR: documentdb realtime for project %s: %v", projectID, err)
			httpError(w, "realtime could not be set up; try again later", status)
			return
		}
		if errors.Is(err, service.ErrNotEnoughCapacity) {
			writeNotEnoughCapacity(w)
			return
		}
		httpError(w, safeError(err), status)
		return
	}
	writeJSON(w, result)
}

func documentDBRealtimeStatus(err error) int {
	switch {
	case errors.Is(err, service.ErrDocumentDBRealtimeNotDocumentDB), errors.Is(err, service.ErrDocumentDBRealtimeNeedsRestart),
		errors.Is(err, service.ErrDocumentDBNotDecodingLogically), errors.Is(err, service.ErrKubernetesOnly):
		return http.StatusConflict
	case errors.Is(err, service.ErrNotEnoughCapacity):
		return capacityRefusalStatus
	}
	return unsettledOr(err, http.StatusInternalServerError)
}
