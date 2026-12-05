package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const errReplicaSourceGone = "project not found"

// ReplicaAPI is what the read-replica routes need of the provisioning service.
type ReplicaAPI interface {
	CreateReadReplica(ctx context.Context, sourceID string, req service.ReplicaRequest) (*domain.DatabaseInstance, error)
	ListReadReplicas(sourceID string) ([]*domain.DatabaseInstance, error)
}

// ReplicaHandler serves a database's read replicas (EXC-956), behind the READREPLICAS feature. The routes sit
// under /api/provision/{projectId}: the source's project gate decides who may call, and the replica is made in
// the source's org, never one a body names.
type ReplicaHandler struct {
	api   ReplicaAPI
	audit auditWriter // nil records nothing
}

func NewReplicaHandler(api ReplicaAPI, audit auditWriter) *ReplicaHandler {
	return &ReplicaHandler{api: api, audit: audit}
}

// Routes mounts the list and the create under /{projectId}/replicas; the gates run before the create only.
func (h *ReplicaHandler) Routes(r chi.Router, createGates ...func(http.Handler) http.Handler) {
	r.Get("/", h.List)
	r.With(createGates...).Post("/", h.Create)
}

// ReplicaView is what a caller sees of a replica.
type ReplicaView struct {
	ProjectID       string     `json:"projectId"`
	ProjectName     string     `json:"projectName"`
	SourceProjectID string     `json:"sourceProjectId"`
	Status          string     `json:"status"`
	CreatedAt       *time.Time `json:"createdAt,omitempty"`
}

func replicaView(inst *domain.DatabaseInstance) ReplicaView {
	view := ReplicaView{ProjectID: inst.ProjectID, ProjectName: inst.ProjectName, SourceProjectID: inst.SourceProjectID, Status: inst.Status}
	if inst.CreatedAt != nil {
		created := inst.CreatedAt.Time
		view.CreatedAt = &created
	}
	return view
}

type replicaCreateRequest struct {
	Name string `json:"name"`
}

func (h *ReplicaHandler) List(w http.ResponseWriter, r *http.Request) {
	sourceID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	replicas, err := h.api.ListReadReplicas(sourceID)
	if err != nil {
		h.writeError(w, sourceID, err)
		return
	}
	views := make([]ReplicaView, 0, len(replicas))
	for _, replica := range replicas {
		views = append(views, replicaView(replica))
	}
	writeJSON(w, map[string]any{"replicas": views})
}

func (h *ReplicaHandler) Create(w http.ResponseWriter, r *http.Request) {
	sourceID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	var req replicaCreateRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req); err != nil {
		httpError(w, errInvalidJSON, http.StatusBadRequest)
		return
	}
	replica, err := h.api.CreateReadReplica(r.Context(), sourceID, service.ReplicaRequest{Name: req.Name, OwnerID: actorID(r)})
	if err != nil {
		h.writeError(w, sourceID, err)
		return
	}
	h.auditCreate(r, sourceID, replica)
	writeJSONStatus(w, http.StatusAccepted, replicaView(replica))
}

func (h *ReplicaHandler) auditCreate(r *http.Request, sourceID string, replica *domain.DatabaseInstance) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]string{"sourceProjectId": sourceID})
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: "read_replica.create", Resource: auditResourceProject, ResourceID: replica.ProjectID, ProjectID: sourceID,
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit read_replica.create on %s: %v", replica.ProjectID, err)
	}
}

func (h *ReplicaHandler) writeError(w http.ResponseWriter, sourceID string, err error) {
	switch {
	case errors.Is(err, service.ErrProjectNotFound):
		httpError(w, errReplicaSourceGone, http.StatusNotFound)
	case errors.Is(err, domain.ErrReplicaSourceUnsuitable), errors.Is(err, service.ErrReplicaLimitReached):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrInvalidReplicaName):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, service.ErrReplicaBuilderUnavailable), errors.Is(err, service.ErrReplicaStoreUnsupported):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	case writeProjectCreationError(w, err):
	default:
		log.Printf("ERROR: read replicas of %s: %v", sourceID, err)
		httpError(w, "the read replica could not be made", http.StatusInternalServerError)
	}
}
