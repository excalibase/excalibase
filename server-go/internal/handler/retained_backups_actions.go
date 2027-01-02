package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	heldBackupIDParam    = "backupId"
	heldRestoreBodyLimit = 4096
	maxHeldDatabaseName  = 63
	errHeldRestoreBody   = `the body is JSON such as {"databaseName":"restored"}, or empty`
)

// restoreBody names the new database; the object to restore is the backup the route names, never the caller's.
type restoreBody struct {
	DatabaseName string `json:"databaseName"`
}

func readRestoreBody(w http.ResponseWriter, r *http.Request) (restoreBody, bool) {
	var body restoreBody
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, heldRestoreBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		httpError(w, errHeldRestoreBody, http.StatusBadRequest)
		return body, false
	}
	if len(body.DatabaseName) > maxHeldDatabaseName {
		httpError(w, errHeldRestoreBody, http.StatusBadRequest)
		return body, false
	}
	return body, true
}

// Restore loads a held backup into a new database of the project it came from and answers 202 with that database;
// the load runs on, and the database is ACTIVE when it ends.
func (h *RetainedBackupsHandler) Restore(w http.ResponseWriter, r *http.Request) {
	orgID := chi.URLParam(r, heldBackupsOrgParam)
	if !h.authorizeFor(w, r, orgID, authz.BackupRestoreRetained) {
		return
	}
	body, ok := readRestoreBody(w, r)
	// A restore makes a database, and one that fails holds no plan slot.
	if !ok || !h.creates.Allow(w, r, orgID) {
		return
	}
	backupID := chi.URLParam(r, heldBackupIDParam)
	started, err := h.actions.Restore(r.Context(), service.HeldRestoreRequest{
		OrgID: orgID, BackupID: backupID, ActorID: auth.GetUser(r.Context()).ID, ClientIP: clientIP(r), DatabaseName: body.DatabaseName})
	if err != nil {
		writeHeldActionError(w, backupID, err)
		return
	}
	writeJSONStatus(w, http.StatusAccepted, started)
}

// DownloadLink answers a short-lived link to the backup's file. It is shown once, to the caller, and never cached.
func (h *RetainedBackupsHandler) DownloadLink(w http.ResponseWriter, r *http.Request) {
	orgID := chi.URLParam(r, heldBackupsOrgParam)
	if !h.authorizeFor(w, r, orgID, authz.BackupDownloadRetained) {
		return
	}
	backupID := chi.URLParam(r, heldBackupIDParam)
	link, err := h.actions.DownloadLink(r.Context(), service.HeldDownloadRequest{
		OrgID: orgID, BackupID: backupID, ActorID: auth.GetUser(r.Context()).ID, ClientIP: clientIP(r)})
	if err != nil {
		writeHeldActionError(w, backupID, err)
		return
	}
	w.Header().Set(cacheControlHeader, cacheNoStore)
	writeJSON(w, link)
}

// writeHeldActionError says plainly why a held backup cannot be restored or downloaded now. What an add of a
// database says (suspension, plan, credit, name) is said as an add says it.
func writeHeldActionError(w http.ResponseWriter, backupID string, err error) {
	switch {
	case errors.Is(err, storage.ErrRetainedBackupNotFound):
		httpError(w, "held backup not found", http.StatusNotFound)
	case errors.Is(err, service.ErrHeldRestoreNotConfigured):
		httpError(w, err.Error(), http.StatusNotImplemented)
	case errors.Is(err, service.ErrHeldBackupUnreadable):
		httpError(w, service.ErrHeldBackupUnreadable.Error(), http.StatusServiceUnavailable)
	case isHeldConflict(err):
		httpError(w, err.Error(), http.StatusConflict)
	default:
		writeAddDatabaseError(w, backupID, err)
	}
}

func isHeldConflict(err error) bool {
	for _, known := range []error{service.ErrHeldRestoreNotRestorable, service.ErrHeldBackupNotCompleted, service.ErrHeldBackupExpiring,
		service.ErrHeldRestoreProjectGone, service.ErrHeldBackupNewer, service.ErrHeldNotDownloadable, service.ErrHeldRestoreIntoStub} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}
