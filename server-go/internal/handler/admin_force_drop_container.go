package handler

import (
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	errProjectNotFound = "project not found"
	forceDropFailedLog = "action=force_drop_project project=%s status=failed err=%v"
)

// forceDropContainer removes a project that exists only as a container, with no database row (EXC-1085): a
// new-style id the database lookup never finds, such as one stuck in pending deletion. It takes the one
// removal a customer's delete of an empty project takes, with the same keep-backups choice (kept unless the
// body confirms they go), and the same audit row as any force drop. A container that still holds a database,
// app or site is refused with 409 and its count. Any other id is the same 404 as before.
func (h *AdminHandler) forceDropContainer(w http.ResponseWriter, r *http.Request, id string) {
	if !domain.IsContainerID(id) {
		httpError(w, errProjectNotFound, http.StatusNotFound)
		return
	}
	container, err := h.provSvc.FindContainer(r.Context(), id)
	switch {
	case errors.Is(err, storage.ErrContainerNotFound), errors.Is(err, service.ErrContainerStoreMissing):
		httpError(w, errProjectNotFound, http.StatusNotFound)
		return
	case err != nil:
		log.Printf(forceDropFailedLog, id, err)
		httpError(w, errContainerFailed, http.StatusInternalServerError)
		return
	}
	opts, reason, err := decodeAdminDrop(r)
	if err != nil {
		httpError(w, backfillBodyInvalid, http.StatusBadRequest)
		return
	}
	if reason == "" {
		httpError(w, errAdminReasonRequired, http.StatusBadRequest)
		return
	}
	choice := storage.KeepBackups
	if opts.DeleteBackups != nil && *opts.DeleteBackups {
		choice = storage.DeleteBackups
	}
	if err := h.provSvc.RemoveEmptyContainer(r.Context(), id, choice); err != nil {
		h.refuseContainerDrop(w, r, id, err)
		return
	}
	user := auth.GetUser(r.Context())
	userID := ""
	if user != nil {
		userID = user.ID
	}
	h.auditFireAndForget(r, &domain.AuditEntry{
		UserID:     userID,
		Action:     "admin.force_drop_project",
		Resource:   auditResourceProject,
		ResourceID: id,
		Details:    fmt.Sprintf("org=%s tier=%s backups=%s reason=%q", container.OrgID, "none", backupDisposition(opts), reason),
	})
	writeJSON(w, map[string]string{statusKey: "deprovisioned", projectParam: id})
}

func (h *AdminHandler) refuseContainerDrop(w http.ResponseWriter, r *http.Request, id string, err error) {
	if errors.Is(err, storage.ErrContainerNotFound) {
		httpError(w, errProjectNotFound, http.StatusNotFound)
		return
	}
	if errors.Is(err, storage.ErrContainerNotEmpty) {
		held, countErr := h.provSvc.ContainerHoldCount(r.Context(), id)
		if countErr != nil || held == 0 {
			httpError(w, errContainerNotEmpty, http.StatusConflict)
			return
		}
		httpError(w, fmt.Sprintf("this project still holds %d service(s); delete them first", held), http.StatusConflict)
		return
	}
	log.Printf(forceDropFailedLog, id, err)
	httpError(w, errContainerFailed, http.StatusInternalServerError)
}
