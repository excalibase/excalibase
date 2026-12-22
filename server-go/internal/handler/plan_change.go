package handler

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// tierChangeRequest is the body of a plan change. tier is the plan the caller
// expects the organization to be on; any other is refused, because a project's
// tier follows its org (EXC-470). A database with one copy restarts: the caller
// either accepts that now (acceptRestart) or names a later time (at, RFC 3339).
// cancelScheduled drops the change planned for later.
type tierChangeRequest struct {
	Tier            domain.TierType `json:"tier"`
	AcceptRestart   bool            `json:"acceptRestart"`
	At              *time.Time      `json:"at"`
	CancelScheduled bool            `json:"cancelScheduled"`
}

// ChangeTier moves the project onto its organization's plan, now or later.
// The answer is the cluster's settings.
func (h *ProvisioningHandler) ChangeTier(w http.ResponseWriter, r *http.Request) {
	var body tierChangeRequest
	if !decodeStrict(w, r, &body) {
		return
	}
	if !domain.IsValidTier(body.Tier) {
		httpError(w, "unknown tier", http.StatusBadRequest)
		return
	}
	if (body.At != nil && (body.AcceptRestart || body.CancelScheduled)) || (body.AcceptRestart && body.CancelScheduled) {
		httpError(w, "send only one of acceptRestart, at or cancelScheduled", http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, projectParam)
	if err := h.changeTier(r.Context(), projectID, body); err != nil {
		writeClusterChangeError(w, projectID, "tier change", err)
		return
	}
	h.writeClusterSettings(w, r, projectID)
}

func (h *ProvisioningHandler) changeTier(ctx context.Context, projectID string, body tierChangeRequest) error {
	switch {
	case body.CancelScheduled:
		return h.svc.CancelScheduledTierChange(ctx, projectID)
	case body.At != nil:
		return h.svc.ScheduleTierChange(ctx, projectID, body.Tier, *body.At)
	case body.AcceptRestart:
		return h.svc.ApplyOrgTier(ctx, projectID, body.Tier, service.AcceptRestart)
	}
	return h.svc.ApplyOrgTier(ctx, projectID, body.Tier)
}
