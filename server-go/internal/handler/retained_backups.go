package handler

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// heldBackupsOrgParam is the org segment of the routes the handler is mounted under.
const heldBackupsOrgParam = "orgId"

// RetainedBackupsHandler shows an org's members the service backups held for projects it deleted. It is
// read-only: nothing restores a held backup yet. Its routes are mounted behind the project-containers gate.
type RetainedBackupsHandler struct {
	source  storage.RetainedServiceBackupReader
	members creditMembers
}

func NewRetainedBackupsHandler(source storage.RetainedServiceBackupReader, members creditMembers) *RetainedBackupsHandler {
	return &RetainedBackupsHandler{source: source, members: members}
}

// OrgRoutes mounts the reads under /api/orgs/{orgId}.
func (h *RetainedBackupsHandler) OrgRoutes(r chi.Router, gate func(http.Handler) http.Handler) {
	r.With(gate).Get("/retained-backups", h.List)
	r.With(gate).Get("/retained-backups/{backupId}", h.Get)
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
}

func viewOfHeldBackup(b storage.RetainedServiceBackup) RetainedBackupView {
	return RetainedBackupView{
		ID: b.ID, ProjectID: b.ContainerID, ProjectName: b.ContainerName, Kind: b.Kind, ServiceID: b.ServiceID,
		Type: b.Type, Status: b.Status, SizeBytes: b.SizeBytes, TakenAt: b.TakenAt, DeletedAt: b.DeletedAt, RetainedUntil: b.RetainedUntil,
	}
}

// errHeldBackupsAdminOnly is what a member below admin is told: they see the org, not its held backups.
const errHeldBackupsAdminOnly = errInsufficientPerms

// authorize answers the request and returns false unless the caller is signed in and an owner or admin of the org.
// Someone outside the org is told it does not exist.
func (h *RetainedBackupsHandler) authorize(w http.ResponseWriter, r *http.Request, orgID string) bool {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, errRetrySignIn, http.StatusUnauthorized)
		return false
	}
	if auth.IsPlatformServicePrincipal(user, auth.GetToken(r.Context())) {
		return true
	}
	member, err := h.members.GetOrgMember(r.Context(), orgID, user.ID)
	if err != nil || member == nil {
		httpError(w, errOrgNotFound, http.StatusNotFound)
		return false
	}
	if !routepolicy.RoleHolds(member.Role, authz.BackupListRetained) {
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
		views = append(views, viewOfHeldBackup(b))
	}
	writeJSON(w, map[string]any{"backups": views, "retentionDays": int(storage.RetainedServiceBackupPeriod / (24 * time.Hour))})
}

func (h *RetainedBackupsHandler) Get(w http.ResponseWriter, r *http.Request) {
	orgID := chi.URLParam(r, heldBackupsOrgParam)
	if !h.authorize(w, r, orgID) {
		return
	}
	held, err := h.source.GetRetainedServiceBackup(r.Context(), orgID, chi.URLParam(r, "backupId"))
	if errors.Is(err, storage.ErrRetainedBackupNotFound) {
		httpError(w, "held backup not found", http.StatusNotFound)
		return
	}
	if err != nil {
		log.Printf("ERROR: read held backup of %s: %v", orgID, err)
		httpError(w, "could not read the held backup", http.StatusInternalServerError)
		return
	}
	writeJSON(w, viewOfHeldBackup(*held))
}
