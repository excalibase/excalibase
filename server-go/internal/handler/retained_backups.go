package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// heldBackupsOrgParam is the org segment of the routes the handler is mounted under.
const heldBackupsOrgParam = "orgId"

// RetainedBackupsHandler shows an org's admins the service backups held for databases it removed, and lets them
// restore one into a new database or download its file (EXC-944). Its routes are mounted behind the
// project-containers gate.
type RetainedBackupsHandler struct {
	source  storage.RetainedServiceBackupReader
	members creditMembers
	actions heldBackupActions

	downloads heldDownloadSlots
	// downloadStall is how long a silent client or store is waited for; zero is linkReadStall.
	downloadStall time.Duration

	// creates limits restores, each of which makes a database; nil allows.
	creates *CreateBudget
}

// heldBackupActions is what restoring and downloading a held backup is done by.
type heldBackupActions interface {
	CanRestore(ctx context.Context, orgID string, backup storage.RetainedServiceBackup) (bool, error)
	Restore(ctx context.Context, req service.HeldRestoreRequest) (*service.HeldRestoreStarted, error)
	DownloadLink(ctx context.Context, req service.HeldDownloadRequest) (*service.HeldDownloadLink, error)
	AuthorizeDownload(ctx context.Context, req service.HeldServeRequest) (*service.HeldDownloadTarget, error)
	RecordDownloadStart(ctx context.Context, target *service.HeldDownloadTarget, clientIP, rangeHeader string)
}

// SetActions mounts the restore and download routes; without it the handler stays read-only.
func (h *RetainedBackupsHandler) SetActions(actions heldBackupActions) { h.actions = actions }

func NewRetainedBackupsHandler(source storage.RetainedServiceBackupReader, members creditMembers) *RetainedBackupsHandler {
	return &RetainedBackupsHandler{source: source, members: members}
}

// OrgRoutes mounts the reads under /api/orgs/{orgId}.
func (h *RetainedBackupsHandler) OrgRoutes(r chi.Router) {
	r.Get("/retained-backups", h.List)
	r.Get("/retained-backups/{backupId}", h.Get)
	if h.actions != nil {
		r.Post("/retained-backups/{backupId}/restore", h.Restore)
		r.Post("/retained-backups/{backupId}/download-link", h.DownloadLink)
	}
}

// RetainedBackupView is what a member sees of a held backup. The stored location, the purge's attempt count
// and its last error are the platform's, and the org id is the caller's own.
type RetainedBackupView struct {
	ID            string    `json:"id"`
	ProjectID     string    `json:"projectId"`
	ProjectName   string    `json:"projectName"`
	Kind          string    `json:"kind"`
	ServiceID     string    `json:"serviceId"`
	Type          string    `json:"type"`
	Status        string    `json:"status"`
	SizeBytes     int64     `json:"sizeBytes"`
	TakenAt       time.Time `json:"takenAt"`
	DeletedAt     time.Time `json:"deletedAt"`
	RetainedUntil time.Time `json:"retainedUntil"`
	// Restorable is true when Restore can load it into a new database; Downloadable when it is one file with a download link.
	Restorable   bool `json:"restorable"`
	Downloadable bool `json:"downloadable"`
}

func viewOfHeldBackup(b storage.RetainedServiceBackup) RetainedBackupView {
	support := service.HeldSupportOf(b)
	return RetainedBackupView{
		Restorable: support.Restorable, Downloadable: support.Downloadable,
		ID: b.ID, ProjectID: b.ContainerID, ProjectName: b.ContainerName, Kind: b.Kind, ServiceID: b.ServiceID,
		Type: b.Type, Status: b.Status, SizeBytes: b.SizeBytes, TakenAt: b.TakenAt, DeletedAt: b.DeletedAt, RetainedUntil: b.RetainedUntil,
	}
}

// errHeldBackupsAdminOnly is what a member below admin is told: they see the org, not its held backups.
const errHeldBackupsAdminOnly = errInsufficientPerms

// authorize answers the request and returns false unless the caller is signed in and an owner or admin of the org.
// Someone outside the org is told it does not exist.
func (h *RetainedBackupsHandler) authorize(w http.ResponseWriter, r *http.Request, orgID string) bool {
	return h.authorizeFor(w, r, orgID, authz.BackupListRetained)
}

// authorizeFor is authorize for the action the route is about.
func (h *RetainedBackupsHandler) authorizeFor(w http.ResponseWriter, r *http.Request, orgID string, action authz.Action) bool {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, errRetrySignIn, http.StatusUnauthorized)
		return false
	}
	if auth.IsPlatformServicePrincipal(user, auth.GetToken(r.Context())) {
		return true
	}
	member, may := mayInOrg(r.Context(), h.members, orgID, user.ID, action)
	if !member {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return false
	}
	if !may {
		httpError(w, errHeldBackupsAdminOnly, http.StatusForbidden)
		return false
	}
	return true
}

func (h *RetainedBackupsHandler) List(w http.ResponseWriter, r *http.Request) {
	orgID := chi.URLParam(r, heldBackupsOrgParam)
	if !h.authorize(w, r, orgID) {
		return
	}
	held, err := h.source.ListRetainedServiceBackups(r.Context(), orgID)
	if err != nil {
		log.Printf("ERROR: list held backups of %s: %v", orgID, err)
		httpError(w, "could not read the held backups", http.StatusInternalServerError)
		return
	}
	views := make([]RetainedBackupView, 0, len(held))
	for _, b := range held {
		view, ok := h.view(w, r, orgID, b)
		if !ok {
			return
		}
		views = append(views, view)
	}
	writeJSON(w, map[string]any{"backups": views, "retentionDays": int(storage.RetainedServiceBackupPeriod / (24 * time.Hour))})
}

func (h *RetainedBackupsHandler) Get(w http.ResponseWriter, r *http.Request) {
	orgID := chi.URLParam(r, heldBackupsOrgParam)
	if !h.authorize(w, r, orgID) {
		return
	}
	held, err := h.source.GetRetainedServiceBackup(r.Context(), orgID, chi.URLParam(r, heldBackupIDParam))
	if errors.Is(err, storage.ErrRetainedBackupNotFound) {
		httpError(w, "held backup not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("ERROR: read held backup of %s: %v", orgID, err)
		httpError(w, "could not read the held backup", http.StatusInternalServerError)
		return
	}
	if view, ok := h.view(w, r, orgID, *held); ok {
		writeJSON(w, view)
	}
}

// view is one held backup as a member reads it, offering Restore only where Restore would take it. It answers the
// request and returns false when that could not be checked.
func (h *RetainedBackupsHandler) view(w http.ResponseWriter, r *http.Request, orgID string, backup storage.RetainedServiceBackup) (RetainedBackupView, bool) {
	view := viewOfHeldBackup(backup)
	if h.actions == nil || !view.Restorable {
		return view, true
	}
	can, err := h.actions.CanRestore(r.Context(), orgID, backup)
	if err != nil {
		log.Printf("ERROR: check held backup %s of %s: %v", safeLog(backup.ID), safeLog(orgID), err)
		httpError(w, "could not read the held backups", http.StatusInternalServerError)
		return view, false
	}
	view.Restorable = can
	return view, true
}
