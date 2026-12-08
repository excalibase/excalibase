package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	auditQueryCancel = "database.query.cancel"
	cancelVerb       = "cancel"
	cancelledKey     = "cancelled"
	auditDatabase    = "database"
	// maxCancelBody bounds a cancel request: a pid and a timestamp.
	maxCancelBody = 1 << 10
)

// WithActivity adds "why is it slow" (EXC-739) to the slow-queries handler; audit records each cancel.
func (h *QueryStatsHandler) WithActivity(activity *service.ActivityService, audit auditWriter) *QueryStatsHandler {
	h.activity, h.audit = activity, audit
	return h
}

// Activity answers the project's running sessions and the lock tree among them.
func (h *QueryStatsHandler) Activity(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	report, err := h.activity.List(r.Context(), projectID)
	if err != nil {
		writeActivityError(w, projectID, "read", err)
		return
	}
	access := custommw.ProjectAccessFromContext(r.Context())
	writeJSON(w, struct {
		*service.ActivityReport
		CanCancel  bool `json:"canCancel"`
		CanExplain bool `json:"canExplain"`
	}{report, access.May(authz.MonitoringCancelQuery), access.May(authz.SchemaExplainSQL)})
}

// Cancel asks one listed session to stop its statement. It answers 204, or 409 when that session is no
// longer running. Every cancel is recorded with who asked.
func (h *QueryStatsHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, projectParam)
	var body struct {
		PID          int    `json:"pid"`
		BackendStart string `json:"backendStart"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCancelBody)).Decode(&body); err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	err := h.activity.Cancel(r.Context(), projectID, body.PID, body.BackendStart)
	if err != nil && !errors.Is(err, service.ErrBackendGone) {
		writeActivityError(w, projectID, cancelVerb, err)
		return
	}
	h.auditCancel(r, projectID, body.PID, err == nil)
	if err != nil {
		httpError(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// auditCancel records that a session was asked to stop, by whom and whether it was still running; never a statement.
func (h *QueryStatsHandler) auditCancel(r *http.Request, projectID string, pid int, stopped bool) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{"pid": pid, cancelledKey: stopped})
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditQueryCancel, Resource: auditDatabase, ResourceID: projectID,
		ProjectID: projectID, Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, auditQueryCancel, safeLog(projectID), err)
	}
}

func writeActivityError(w http.ResponseWriter, projectID, what string, err error) {
	switch {
	case errors.Is(err, service.ErrCancelInput):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, service.ErrActivityPostgresOnly):
		httpError(w, err.Error(), http.StatusConflict)
	default:
		writeQueryStatsError(w, projectID, "activity "+what, err)
	}
}
