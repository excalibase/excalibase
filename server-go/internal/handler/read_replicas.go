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
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const errReplicaSourceGone = "project not found"

// ReplicaAPI is what the read-replica routes need of the provisioning service.
type ReplicaAPI interface {
	CreateReadReplica(ctx context.Context, sourceID string, req service.ReplicaRequest) (*domain.DatabaseInstance, error)
	ListReadReplicas(sourceID string) ([]*domain.DatabaseInstance, error)
	// PromoteReadReplica turns one replica of the source into a standalone primary, by hand and one way.
	PromoteReadReplica(ctx context.Context, sourceID, replicaID string) (*domain.DatabaseInstance, error)
	// ReplicaLag reads how far a running replica is behind its source.
	ReplicaLag(ctx context.Context, replica *domain.DatabaseInstance) (*domain.ReplicaLag, error)
}

// ReplicaHandler serves a database's read replicas (EXC-956), behind the READREPLICAS feature. The routes sit
// under /api/provision/{projectId}: the source's project gate decides who may call, and the replica is made in
// the source's org, never one a body names.
type ReplicaHandler struct {
	api   ReplicaAPI
	audit auditWriter // nil records nothing
	lags  lagReader
}

func NewReplicaHandler(api ReplicaAPI, audit auditWriter) *ReplicaHandler {
	return &ReplicaHandler{api: api, audit: audit, lags: newLagReader(api)}
}

// Routes mounts the list, the create and the promotion under /{projectId}/replicas; the gates run before the
// create and the promotion only.
func (h *ReplicaHandler) Routes(r chi.Router, createGates ...func(http.Handler) http.Handler) {
	r.Get("/", h.List)
	r.With(createGates...).Post("/", h.Create)
	r.With(createGates...).Post("/{replicaId}/promote", h.Promote)
}

// ReplicaView is what a caller sees of a replica.
type ReplicaView struct {
	ProjectID       string     `json:"projectId"`
	ProjectName     string     `json:"projectName"`
	SourceProjectID string     `json:"sourceProjectId"`
	Status          string     `json:"status"`
	CreatedAt       *time.Time `json:"createdAt,omitempty"`
	// Lag is how far the replica is behind its source; absent when it could not be read.
	Lag *domain.ReplicaLag `json:"lag,omitempty"`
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
	lags := h.lags.readAll(r.Context(), replicas)
	views := make([]ReplicaView, 0, len(replicas))
	for index, replica := range replicas {
		view := replicaView(replica)
		view.Lag = lags[index]
		views = append(views, view)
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

// PromotedView is what a caller sees of a replica that is a standalone database now.
type PromotedView struct {
	ProjectID   string `json:"projectId"`
	ProjectName string `json:"projectName"`
	Status      string `json:"status"`
	Promoted    bool   `json:"promoted"`
}

// Promote turns a replica into a standalone primary. It is one way, so the body names nothing: the replica is in
// the path, and the source's Admin is who decides. A promotion that stopped half way answers 502 and is finished
// by asking again.
func (h *ReplicaHandler) Promote(w http.ResponseWriter, r *http.Request) {
	sourceID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	replicaID := chi.URLParam(r, "replicaId")
	if !isValidID(replicaID) {
		httpError(w, "invalid replicaId", http.StatusBadRequest)
		return
	}
	promoted, err := h.api.PromoteReadReplica(r.Context(), sourceID, replicaID)
	if errors.Is(err, service.ErrPromotionUnfinished) {
		h.auditPromotion(r, "read_replica.promote_unfinished", sourceID, replicaID)
	}
	if err != nil {
		h.writeError(w, sourceID, err)
		return
	}
	h.auditPromotion(r, "read_replica.promote", sourceID, promoted.ProjectID)
	writeJSON(w, PromotedView{ProjectID: promoted.ProjectID, ProjectName: promoted.ProjectName, Status: promoted.Status, Promoted: !promoted.IsReadReplica()})
}

// auditPromotion records a promotion's outcome. The promotion has run to its end whether or not the caller is still
// there, so the record is written on a context that outlives the request. The reason an unfinished one stopped is
// in the log, not in the record.
func (h *ReplicaHandler) auditPromotion(r *http.Request, action, sourceID, replicaID string) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]string{"sourceProjectId": sourceID})
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: action, Resource: auditResourceProject, ResourceID: replicaID, ProjectID: sourceID,
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: actorID(r),
	}
	if err := h.audit.LogAudit(context.WithoutCancel(r.Context()), entry); err != nil {
		log.Printf(auditFailureFormat, action, replicaID, err)
	}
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
	case errors.Is(err, domain.ErrReplicaSourceUnsuitable), errors.Is(err, service.ErrReplicaLimitReached), isPromotionRefusal(err):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrPromotionUnfinished):
		log.Printf("ERROR: promote a replica of %s: %v", sourceID, err)
		httpError(w, service.ErrPromotionUnfinished.Error(), http.StatusBadGateway)
	case errors.Is(err, service.ErrInvalidReplicaName):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, service.ErrReplicaBuilderUnavailable), errors.Is(err, service.ErrReplicaStoreUnsupported), errors.Is(err, service.ErrReplicaPromoteUnavailable), errors.Is(err, service.ErrPromotionNoBackupStore):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
	case writeProjectCreationError(w, err):
	default:
		log.Printf("ERROR: read replicas of %s: %v", sourceID, err)
		httpError(w, "the read replica could not be made", http.StatusInternalServerError)
	}
}

// isPromotionRefusal is a promotion the replica's state refuses: not ready, still being built, already promoted,
// or another operation holds it. Each is the caller's to wait out, not a fault.
func isPromotionRefusal(err error) bool {
	return errors.Is(err, service.ErrReplicaNotReady) || errors.Is(err, service.ErrProjectNotActive) ||
		errors.Is(err, storage.ErrNotAReplica) || errors.Is(err, storage.ErrReplicaNotRunning) ||
		errors.Is(err, service.ErrProjectOperationRunning) || errors.Is(err, storage.ErrProjectBusy)
}
