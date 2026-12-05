package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

const auditTimeout = 3 * time.Second

// AdminDBIsolationHandler is the platform admin's "isolate / restore" of a
// database under attack (EXC-921). By hand only: nothing calls it but a
// platform admin's session, and each call is audited with its written reason.
type AdminDBIsolationHandler struct {
	api   service.DBIsolationAPI
	audit auditWriter
	flags features.Flags
}

func NewAdminDBIsolationHandler(api service.DBIsolationAPI, audit auditWriter, flags features.Flags) *AdminDBIsolationHandler {
	return &AdminDBIsolationHandler{api: api, audit: audit, flags: flags}
}

// SetAPI replaces the API at startup, once the install's endpoints are built.
func (h *AdminDBIsolationHandler) SetAPI(api service.DBIsolationAPI) { h.api = api }

// Routes mounts under /api/admin/db-isolation. Anyone but a platform admin's
// session gets an unmounted route's 404, and the flag is checked after that.
func (h *AdminDBIsolationHandler) Routes(r chi.Router) {
	r.Use(staffOnlyOr404)
	r.Use(features.Require(h.flags, features.DBIsolate))
	r.Get("/", h.status)
	r.Post("/{projectId}/isolate", h.move("admin.db_isolate", func(ctx context.Context, projectID string) (service.DBIsolationResult, error) {
		return h.api.Isolate(ctx, projectID)
	}))
	r.Post("/{projectId}/restore", h.move("admin.db_restore", func(ctx context.Context, projectID string) (service.DBIsolationResult, error) {
		return h.api.Restore(ctx, projectID)
	}))
}

func (h *AdminDBIsolationHandler) status(w http.ResponseWriter, r *http.Request) {
	status, err := h.api.Status(r.Context())
	if err != nil {
		log.Printf("ERROR: database isolation status: %v", err)
		httpError(w, "isolation status could not be read", http.StatusInternalServerError)
		return
	}
	writeJSON(w, status)
}

type isolationMove func(ctx context.Context, projectID string) (service.DBIsolationResult, error)

func (h *AdminDBIsolationHandler) move(action string, run isolationMove) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		projectID := chi.URLParam(r, projectParam)
		if !domain.ValidDBEndpointLabel(projectID) {
			httpError(w, "project id is not valid", http.StatusBadRequest)
			return
		}
		reason, ok := decodeReason(w, r)
		if !ok {
			return
		}
		if reason = cleanAdminReason(reason); reason == "" {
			httpError(w, errAdminReasonRequired, http.StatusBadRequest)
			return
		}
		result, err := run(r.Context(), projectID)
		h.record(r, action, projectID, reason, result, err)
		if err != nil {
			isolationFailure(w, action, projectID, err)
			return
		}
		writeJSON(w, result)
	}
}

// record writes the audit row before answering; the move has already
// happened either way, so a failed write is logged, not returned.
func (h *AdminDBIsolationHandler) record(r *http.Request, action, projectID, reason string, result service.DBIsolationResult, moveErr error) {
	if h.audit == nil {
		return
	}
	outcome := "done"
	if moveErr != nil {
		outcome = reasonFailed
	}
	userID := ""
	if user := auth.GetUser(r.Context()); user != nil {
		userID = user.ID
	}
	now := time.Now()
	entry := &domain.AuditEntry{
		UserID: userID, Action: action, Resource: auditResourceProject, ResourceID: projectID, ProjectID: projectID,
		Details:   fmt.Sprintf("outcome=%s pool=%s service=%s dns=%s reason=%q", outcome, result.Pool, result.ServiceAddress, result.DNSAddress, reason),
		IPAddress: clientIP(r), Timestamp: &now,
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditTimeout)
	defer cancel()
	if err := h.audit.LogAudit(ctx, entry); err != nil {
		log.Printf("ERROR: audit %s project=%s: %v", action, projectID, err)
	}
}

// isolationFailure answers the reason an admin can act on; anything else is
// logged and answered without internals.
func isolationFailure(w http.ResponseWriter, action, projectID string, err error) {
	log.Printf("WARN: %s project=%s: %v", action, projectID, err)
	switch {
	case errors.Is(err, service.ErrDBIsolationUnavailable), errors.Is(err, service.ErrProjectOperationRunning):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrDBIsolationNotPublic):
		httpError(w, service.ErrDBIsolationNotPublic.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrDBIsolationNotServable):
		httpError(w, service.ErrDBIsolationNotServable.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrDBIsolationProjectNotFound):
		httpError(w, service.ErrDBIsolationProjectNotFound.Error(), http.StatusNotFound)
	case errors.Is(err, service.ErrDBIsolationPutBackFailed):
		httpError(w, service.ErrDBIsolationPutBackFailed.Error(), http.StatusInternalServerError)
	case errors.Is(err, service.ErrDBIsolationAddressInUse):
		httpError(w, service.ErrDBIsolationAddressInUse.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrDBIsolationNotObserved):
		httpError(w, service.ErrDBIsolationNotObserved.Error(), http.StatusServiceUnavailable)
	default:
		httpError(w, "isolation failed", http.StatusInternalServerError)
	}
}
