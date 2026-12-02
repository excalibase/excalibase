package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

const (
	auditActionReviewDismiss = "behaviour.review.dismiss"
	auditResourceReview      = "abuse_review"
	maxDismissReason         = 500
	// maxReviewsListed keeps one response small; the total says how many there are.
	maxReviewsListed = 500
)

// BehaviourReviews is what the behaviour column reads and writes.
type BehaviourReviews interface {
	ListReviews(ctx context.Context, status string, untriaged bool) ([]behaviour.Review, error)
	DismissReview(ctx context.Context, id int64, actor, reason string, now time.Time, muteDays int) error
}

// AdminBehaviourHandler serves the behaviour reviews to staff (EXC-844). It has
// the console's gate: manage_orgs and a signed-in session, since the rows name
// accounts by address. Dismissing is the only write; it can stop or limit nothing.
type AdminBehaviourHandler struct {
	reviews  BehaviourReviews
	audit    AuditLogger
	muteDays int

	runs       RunStates
	detecting  bool
	staleAfter time.Duration
	now        func() time.Time
}

// RunStates reads the detection run ledger.
type RunStates interface {
	LatestRunState(ctx context.Context) (behaviour.RunState, error)
}

// WithDetection says whether the detector runs here and where its ledger is, so the list can say whether detection can see.
func (h *AdminBehaviourHandler) WithDetection(runs RunStates, detecting bool, staleAfter time.Duration, now func() time.Time) *AdminBehaviourHandler {
	h.runs, h.detecting, h.staleAfter, h.now = runs, detecting, staleAfter, now
	return h
}

// AuditLogger records an admin's action.
type AuditLogger interface {
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

func NewAdminBehaviourHandler(reviews BehaviourReviews, audit AuditLogger, muteDays int) *AdminBehaviourHandler {
	return &AdminBehaviourHandler{reviews: reviews, audit: audit, muteDays: muteDays, now: time.Now}
}

// Routes mounts under /api/admin/behaviour; the caller has authenticated the request.
func (h *AdminBehaviourHandler) Routes(r chi.Router) {
	r.Use(auth.RequirePermission(auth.PermManageOrgs))
	// The list names owners by address, so reading it needs a signed-in session too, until a read-only
	// capability exists for a triage reader (EXC-756).
	r.Use(requireSession)
	r.Get("/reviews", h.List)
	r.Post("/reviews/{id}/dismiss", h.Dismiss)
}

type reviewView struct {
	ID          int64              `json:"id"`
	OwnerID     string             `json:"ownerId"`
	OwnerEmail  string             `json:"ownerEmail"`
	OrgID       string             `json:"orgId"`
	ProjectID   string             `json:"projectId"`
	ProjectName string             `json:"projectName"`
	AppID       string             `json:"appId"`
	AppName     string             `json:"appName"`
	Tier        string             `json:"tier"`
	Level       string             `json:"level"`
	Signal      string             `json:"signal"`
	Status      string             `json:"status"`
	FirstSeen   time.Time          `json:"firstSeen"`
	LastSeen    time.Time          `json:"lastSeen"`
	Peak        float64            `json:"peak"`
	Evidence    map[string]float64 `json:"evidence"`
	// TriageNote is what a triage reader wrote about the review; null until one does.
	TriageNote *string `json:"triageNote"`
}

var reviewStatuses = map[string]bool{behaviour.StatusOpen: true, behaviour.StatusDismissed: true, behaviour.StatusActioned: true}

// statusKey is the query parameter that picks which reviews are listed, and the key a dismissal answers with.
const statusKey = "status"

// stateUnknown is the run state before any detection run is on record.
const stateUnknown = "unknown"

func (h *AdminBehaviourHandler) List(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get(statusKey)
	if status == "" {
		status = behaviour.StatusOpen
	}
	if !reviewStatuses[status] {
		httpError(w, "status must be open, dismissed or actioned", http.StatusBadRequest)
		return
	}
	untriaged, err := optionalBool(r.URL.Query().Get("untriaged"))
	if err != nil {
		httpError(w, "untriaged must be true or false", http.StatusBadRequest)
		return
	}
	reviews, err := h.reviews.ListReviews(r.Context(), status, untriaged)
	if err != nil {
		consoleFailure(w, "behaviour reviews", err)
		return
	}
	items := make([]reviewView, 0, min(len(reviews), maxReviewsListed))
	for _, review := range reviews[:min(len(reviews), maxReviewsListed)] {
		items = append(items, reviewView{
			ID: review.ID, OwnerID: review.OwnerID, OwnerEmail: review.OwnerEmail, OrgID: review.OrgID,
			ProjectID: review.ProjectID, ProjectName: review.ProjectName, AppID: review.AppID, AppName: review.AppName,
			Tier: review.Tier, Level: behaviour.LevelReview, Signal: review.Signal, Status: review.Status, FirstSeen: review.FirstSeen,
			LastSeen: review.LastSeen, Peak: review.Peak, Evidence: review.Evidence, TriageNote: review.TriageNote,
		})
	}
	writeJSON(w, map[string]any{"items": items, "total": len(reviews), "detection": h.detection(r.Context())})
}

func (h *AdminBehaviourHandler) Dismiss(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		httpError(w, "the review id must be a number", http.StatusBadRequest)
		return
	}
	reason, ok := decodeReason(w, r)
	reason = strings.TrimSpace(reason)
	if !ok {
		return
	}
	if reason == "" || len(reason) > maxDismissReason {
		httpError(w, "a reason of 1 to 500 characters is required", http.StatusBadRequest)
		return
	}
	actor := consoleActor(r)
	err = h.reviews.DismissReview(r.Context(), id, actor.ID, reason, time.Now(), h.muteDays)
	if errors.Is(err, behaviour.ErrReviewNotOpen) {
		httpError(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		consoleFailure(w, "dismiss behaviour review", err)
		return
	}
	entry := &domain.AuditEntry{UserID: actor.ID, Action: auditActionReviewDismiss, Resource: auditResourceReview,
		ResourceID: strconv.FormatInt(id, 10), Details: reason, IPAddress: actor.IP}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf("ERROR: audit %s %d: %v", auditActionReviewDismiss, id, err)
	}
	writeJSON(w, map[string]any{"id": id, statusKey: behaviour.StatusDismissed})
}

// detectionView is whether detection can see, for the admin banner. State is
// off, starting, ok, partial, blind or unknown: unknown is a ledger that
// cannot be read, and it never passes for ok.
type detectionView struct {
	behaviour.Health
	UnmeasuredApps []behaviour.Unmeasured `json:"unmeasuredApps"`
}

func (h *AdminBehaviourHandler) detection(ctx context.Context) detectionView {
	if !h.detecting {
		return detectionView{Health: behaviour.Health{State: "off"}, UnmeasuredApps: []behaviour.Unmeasured{}}
	}
	if h.runs == nil {
		return detectionView{Health: behaviour.Health{State: stateUnknown}, UnmeasuredApps: []behaviour.Unmeasured{}}
	}
	state, err := h.runs.LatestRunState(ctx)
	if err != nil {
		log.Printf("ERROR: admin behaviour: read the run ledger: %v", err)
		return detectionView{Health: behaviour.Health{State: stateUnknown}, UnmeasuredApps: []behaviour.Unmeasured{}}
	}
	view := detectionView{Health: behaviour.Assess(state, h.now(), h.staleAfter), UnmeasuredApps: []behaviour.Unmeasured{}}
	if state.Latest != nil && state.Latest.Unmeasured != nil {
		view.UnmeasuredApps = state.Latest.Unmeasured
	}
	return view
}
