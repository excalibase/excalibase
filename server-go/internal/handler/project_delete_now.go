package handler

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	auditProjectDeleteNow = "project.delete_now"
	errDeleteNowConfirm   = "type the project id exactly to delete it now"
	errDeleteNowBackups   = "deleting now always deletes the backups too"
)

// deleteNow is DELETE with deleteNow: true (EXC-1111b). It skips the 7-day wait, at the start or while the
// wait runs, and deletes the backups too. The person must have typed the project's id; the check is here, not
// only in the page, so a script cannot delete by accident.
func (h *ProvisioningHandler) deleteNow(w http.ResponseWriter, r *http.Request, projectID, shownID string, body deprovisionBody, opts service.DeprovisionOptions) {
	if body.Confirm != shownID {
		httpError(w, errDeleteNowConfirm, http.StatusBadRequest)
		return
	}
	if opts.DeleteBackups != nil && !*opts.DeleteBackups {
		httpError(w, errDeleteNowBackups, http.StatusBadRequest)
		return
	}
	tenant, _ := custommw.TenantIDFromContext(r.Context())
	log.Printf("tenant=%s action=delete_now path=%s", safeLog(tenant), safeLog(r.URL.Path))
	inst, _ := h.svc.GetInstance(projectID)
	if prefersRespondAsync(r) {
		deleting, err := h.svc.DeleteNowInBackground(r.Context(), projectID, opts)
		if err != nil {
			log.Printf("tenant=%s action=delete_now status=failed err=%v", safeLog(tenant), err)
			writeDeprovisionError(w, err)
			return
		}
		h.auditDeleteNow(r, projectID)
		if deleting != nil {
			writeJSONStatus(w, http.StatusAccepted, map[string]interface{}{
				projectParam: shownID, statusKey: deleting.Status, deleteBackupsKey: true,
			})
			return
		}
		writeJSON(w, h.deleteResponse(shownID, inst))
		return
	}
	// The audit entry is written after the answer when the teardown outlasts it, so it keeps its own request.
	asked := r.Clone(context.WithoutCancel(r.Context()))
	_, ended, err := withinAnswerLimit(r, "deprovision", func(ctx context.Context) (*domain.DatabaseInstance, error) {
		if err := h.svc.DeleteNow(ctx, projectID, opts); err != nil {
			log.Printf("tenant=%s action=delete_now status=failed err=%v", safeLog(tenant), err)
			return nil, err
		}
		h.auditDeleteNow(asked, projectID)
		return nil, nil
	})
	if !ended {
		h.answerDeletionStillRunning(w, projectID, shownID, true)
		return
	}
	if err != nil {
		writeDeprovisionError(w, err)
		return
	}
	if inst != nil {
		inst.DeletionDeleteBackups = true
	}
	writeJSON(w, h.deleteResponse(shownID, inst))
}

// auditDeleteNow records who asked for the project to go now, once the request was accepted.
func (h *ProvisioningHandler) auditDeleteNow(r *http.Request, projectID string) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]any{"backupsDeleted": true})
	now := time.Now()
	entry := &domain.AuditEntry{UserID: actorID(r), Action: auditProjectDeleteNow, Resource: auditResourceProject,
		ResourceID: projectID, ProjectID: projectID, Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, auditProjectDeleteNow, safeLog(projectID), err)
	}
}
