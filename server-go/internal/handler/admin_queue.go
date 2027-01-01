package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// QueueStaff is what staff may do with the queue.
type QueueStaff interface {
	RouteQueue(ctx context.Context) (storage.Queue, error)
	HoldRoute(ctx context.Context, projectID string) (found, running bool, err error)
	StartRoute(ctx context.Context, projectID string) (found bool, err error)
	// Accept lets a stopped queue go on when it is still as seen.
	Accept(ctx context.Context, seen storage.QueueBefore) (bool, error)
}

// AdminQueueHandler serves the queue of projects' jobs to a platform admin's session (EXC-1479).
type AdminQueueHandler struct {
	queue QueueStaff
	audit auditWriter
	// ring tells every server to look; nil without a bus.
	ring func(projectID string)
}

// queueAccepted is the answer's field when staff accepted the stopped queue.
const queueAccepted = "accepted"

func NewAdminQueueHandler(queue QueueStaff, audit auditWriter, ring func(projectID string)) *AdminQueueHandler {
	return &AdminQueueHandler{queue: queue, audit: audit, ring: ring}
}

// Routes mounts under /api/admin/queue. Anyone else gets an unmounted route's 404.
func (h *AdminQueueHandler) Routes(r chi.Router) {
	r.Use(StaffOnlyOr404)
	r.Get("/", h.list)
	r.Post("/accept", h.accept)
	r.Post("/{projectId}/hold", h.hold)
	r.Post("/{projectId}/start", h.start)
}

const errQueueJobGone = "this project has no open job"

func (h *AdminQueueHandler) list(w http.ResponseWriter, r *http.Request) {
	queue, err := h.queue.RouteQueue(r.Context())
	if err != nil {
		queueFailure(w, "read the queue", err)
		return
	}
	writeJSON(w, queue)
}

func (h *AdminQueueHandler) hold(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.named(w, r, "queue.hold", nil)
	if !ok {
		return
	}
	found, running, err := h.queue.HoldRoute(r.Context(), projectID)
	if found && h.ring != nil {
		h.ring(projectID) // the server that is at it stops now, not at its next look
	}
	h.answer(w, "hold a job", found, err, map[string]any{"onHold": true, "stepStillRunning": running})
}

func (h *AdminQueueHandler) start(w http.ResponseWriter, r *http.Request) {
	projectID, ok := h.named(w, r, "queue.start", nil)
	if !ok {
		return
	}
	found, err := h.queue.StartRoute(r.Context(), projectID)
	if found && h.ring != nil {
		h.ring(projectID)
	}
	h.answer(w, "start a job", found, err, map[string]any{"onHold": false})
}

func (h *AdminQueueHandler) answer(w http.ResponseWriter, what string, found bool, err error, body map[string]any) {
	switch {
	case err != nil:
		queueFailure(w, what, err)
	case !found:
		httpError(w, errQueueJobGone, http.StatusNotFound)
	default:
		writeJSON(w, body)
	}
}

func (h *AdminQueueHandler) accept(w http.ResponseWriter, r *http.Request) {
	var seen *storage.QueueBefore
	if _, ok := h.named(w, r, "queue.accept", &seen); !ok {
		return
	}
	accepted, err := h.queue.Accept(r.Context(), *seen)
	switch {
	case err != nil:
		queueFailure(w, "let the queue go on", err)
	case !accepted:
		httpError(w, "the queue has changed since you looked, or is not stopped; look at it again", http.StatusConflict)
	default:
		writeJSON(w, map[string]any{queueAccepted: true})
	}
}

// named reads the reason and writes who, what and why into the audit log before anything is done: without a name nothing
// happens. seen is asked for when the action needs what the page showed.
func (h *AdminQueueHandler) named(w http.ResponseWriter, r *http.Request, action string, seen **storage.QueueBefore) (string, bool) {
	projectID := chi.URLParam(r, projectParam)
	if seen == nil && !domain.ValidDBEndpointLabel(projectID) {
		httpError(w, "project id is not valid", http.StatusBadRequest)
		return "", false
	}
	var body struct {
		Reason string               `json:"reason"`
		Seen   *storage.QueueBefore `json:"seen"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		httpError(w, backfillBodyInvalid, http.StatusBadRequest)
		return "", false
	}
	reason := cleanAdminReason(body.Reason)
	if reason == "" {
		httpError(w, errAdminReasonRequired, http.StatusBadRequest)
		return "", false
	}
	details := fmt.Sprintf("reason=%q", reason)
	if seen != nil {
		if body.Seen == nil {
			httpError(w, "say what you have seen: jobs, highest and onHold as the queue showed them", http.StatusBadRequest)
			return "", false
		}
		*seen = body.Seen
		details = fmt.Sprintf("jobs=%d highest=%d on_hold=%d %s", body.Seen.Jobs, body.Seen.Highest, body.Seen.OnHold, details)
	}
	now := time.Now()
	entry := &domain.AuditEntry{UserID: auth.GetUser(r.Context()).ID, Action: action, Resource: auditResourceProject, ResourceID: projectID, ProjectID: projectID,
		Details: details, IPAddress: clientIP(r), Timestamp: &now}
	ctx, cancel := context.WithTimeout(r.Context(), auditTimeout)
	defer cancel()
	if err := h.audit.LogAudit(ctx, entry); err != nil {
		queueFailure(w, "write the audit log, so nothing was done", err)
		return "", false
	}
	return projectID, true
}

func queueFailure(w http.ResponseWriter, what string, err error) {
	log.Printf("ERROR: queue: %s: %s", what, logsafe.Note(err.Error()))
	httpError(w, "could not "+what+"; try again", http.StatusServiceUnavailable)
}
