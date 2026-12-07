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

const (
	auditPromotionRequested  = "read_replica.promote_requested"
	auditPromotionDone       = "read_replica.promote"
	auditPromotionUnfinished = "read_replica.promote_unfinished"
)

// PromotionView is what a caller sees of a replica's promotion. StatusURL is where to poll until State is done or
// failed; Message is a customer-safe sentence, present only when it failed.
type PromotionView struct {
	ReplicaID string `json:"replicaId"`
	State     string `json:"state"`
	Message   string `json:"message,omitempty"`
	StatusURL string `json:"statusUrl"`
}

func promotionView(sourceID string, promotion *service.ReplicaPromotion) PromotionView {
	return PromotionView{
		ReplicaID: promotion.ReplicaID, State: string(promotion.State), Message: promotion.Message,
		StatusURL: "/api/provision/" + sourceID + "/replicas/" + promotion.ReplicaID + "/promotion",
	}
}

// Promote claims the promotion of a replica and answers 202 with the URL to poll. It is one way, so the body names
// nothing: the replica is in the path, and the source's Admin is who decides. Everything that refuses a promotion
// is answered here, before anything is changed; what goes wrong after is on the status.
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
	recorder := h.promotionRecorder(r, sourceID, replicaID)
	started, err := h.api.StartReadReplicaPromotion(r.Context(), sourceID, replicaID, recorder.outcome)
	if err != nil {
		h.writeError(w, sourceID, err)
		return
	}
	if !started.Joined {
		recorder.write(auditPromotionRequested)
	}
	writeJSONStatus(w, http.StatusAccepted, promotionView(sourceID, started))
}

// PromotionStatus answers where a replica's promotion stands.
func (h *ReplicaHandler) PromotionStatus(w http.ResponseWriter, r *http.Request) {
	sourceID, ok := projectIDFromPath(w, r)
	if !ok {
		return
	}
	replicaID := chi.URLParam(r, "replicaId")
	if !isValidID(replicaID) {
		httpError(w, "invalid replicaId", http.StatusBadRequest)
		return
	}
	status, err := h.api.ReadReplicaPromotion(r.Context(), sourceID, replicaID)
	if errors.Is(err, service.ErrNoPromotion) {
		httpError(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		h.writeError(w, sourceID, err)
		return
	}
	writeJSON(w, promotionView(sourceID, status))
}

// promotionRecorder writes the audit entries of one promotion. It keeps who asked and from where, because the
// outcome is known long after the request has gone, and writes on a context that outlives it. The reason an
// unfinished promotion stopped is in the log, not in the record.
type promotionRecorder struct {
	h         *ReplicaHandler
	sourceID  string
	replicaID string
	ip        string
	userID    string
	asked     time.Time
	detached  func() context.Context
}

func (h *ReplicaHandler) promotionRecorder(r *http.Request, sourceID, replicaID string) *promotionRecorder {
	return &promotionRecorder{h: h, sourceID: sourceID, replicaID: replicaID, ip: clientIP(r), userID: actorID(r), asked: time.Now(), detached: detach(r.Context())}
}

// outcome is told how the background run ended.
func (p *promotionRecorder) outcome(err error) {
	if err != nil {
		p.write(auditPromotionUnfinished)
		return
	}
	p.write(auditPromotionDone)
}

// auditResumed records the end of a promotion a restarted platform ran on; nobody asked for it now, so the actor is
// the system.
func (h *ReplicaHandler) auditResumed(ctx context.Context, sourceID, replicaID string, err error) {
	recorder := &promotionRecorder{h: h, sourceID: sourceID, replicaID: replicaID, userID: promotionSystemActor, detached: detach(ctx)}
	recorder.outcome(err)
}

// promotionSystemActor is the actor of an audit entry the platform wrote on its own.
const promotionSystemActor = "system"

func (p *promotionRecorder) write(action string) {
	if p.h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]string{"sourceProjectId": p.sourceID})
	at := time.Now()
	if action == auditPromotionRequested {
		at = p.asked
	}
	entry := &domain.AuditEntry{
		Action: action, Resource: auditResourceProject, ResourceID: p.replicaID, ProjectID: p.sourceID,
		Details: string(details), IPAddress: p.ip, Timestamp: &at, UserID: p.userID,
	}
	if err := p.h.audit.LogAudit(p.detached(), entry); err != nil {
		log.Printf(auditFailureFormat, action, p.replicaID, err)
	}
}

// detach is the request's context without its cancellation, handed out when the run ends.
func detach(ctx context.Context) func() context.Context {
	kept := context.WithoutCancel(ctx)
	return func() context.Context { return kept }
}
