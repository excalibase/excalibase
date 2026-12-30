package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/go-chi/chi/v5"
)

const (
	stuckHandOverPath = "/stuck-account-deletions/{userId}/orgs/{orgId}/hand-over"
	ownerIDKey        = "ownerId"
)

// StuckHandOverRoutes mounts on the console's needs-attention router, which has the gate: manage_orgs and a
// signed-in session. Without a deletion service that hands over, nothing is mounted.
func (h *AccountDeleteHandler) StuckHandOverRoutes(r chi.Router) {
	svc, ok := h.svc.(stuckHandOver)
	if !ok {
		return
	}
	r.Get(stuckHandOverPath, func(w http.ResponseWriter, r *http.Request) {
		choice, err := svc.HandOverChoice(r.Context(), chi.URLParam(r, paramMemberID), chi.URLParam(r, iamOrgParam))
		if err != nil {
			writeStuckHandOverError(w, err)
			return
		}
		writeJSON(w, choice)
	})
	r.Post(stuckHandOverPath, func(w http.ResponseWriter, r *http.Request) { h.handOverStuck(w, r, svc) })
}

// handOverStuck is staff handing a stuck deletion's org to somebody in it; audited, and both people are mailed.
func (h *AccountDeleteHandler) handOverStuck(w http.ResponseWriter, r *http.Request, svc stuckHandOver) {
	staff := auth.GetUser(r.Context())
	if staff == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body struct {
		ToUserID string `json:"toUserId"`
	}
	if !decodeAccountDeleteBody(w, r, &body) {
		return
	}
	if body.ToUserID == "" {
		httpError(w, "name the person to hand the organization to", http.StatusBadRequest)
		return
	}
	userID := chi.URLParam(r, paramMemberID)
	moved, err := svc.HandOverStuck(r.Context(), staff.ID, userID, chi.URLParam(r, iamOrgParam), body.ToUserID)
	if err != nil {
		writeStuckHandOverError(w, err)
		return
	}
	h.auditTransfer(r, staff.ID, moved, map[string]string{"from": userID, "to": body.ToUserID, "by": "staff"})
	if h.notifier != nil {
		h.notifier.OwnershipTransferred(moved)
	}
	writeJSON(w, map[string]string{statusKey: "transferred", iamOrgParam: moved.OrgID, ownerIDKey: body.ToUserID})
}

func writeStuckHandOverError(w http.ResponseWriter, err error) {
	var held *accountdelete.OwnershipHeldError
	var full *accountdelete.PlanFullError
	switch {
	case errors.As(err, &full):
		httpError(w, "Nothing was handed over: a project the deletion stopped cannot come back. "+full.Reason+
			". Staff can change the organization's plan; an Owner or Admin in it can delete a project. Then hand over again.", http.StatusConflict)
	case errors.Is(err, accountdelete.ErrHandOverToSelf):
		httpError(w, accountdelete.ErrHandOverToSelf.Error(), http.StatusConflict)
	case errors.As(err, &held):
		httpError(w, "The leaving account's password, email or two-step sign-in changed recently. The organization can be handed over from "+
			held.Until.UTC().Format("2 January 2006, 15:04")+" UTC.", http.StatusConflict)
	case errors.Is(err, accountdelete.ErrBusy):
		httpError(w, "the deletion is being worked on right now; try again in a minute", http.StatusConflict)
	case errors.Is(err, accountdelete.ErrProjectsNotBack):
		log.Printf("ERROR: hand over a stuck deletion's org: %v", err)
		httpError(w, accountdelete.ErrProjectsNotBack.Error(), http.StatusConflict)
	case errors.Is(err, accountdelete.ErrNotStuck):
		httpError(w, accountdelete.ErrNotStuck.Error(), http.StatusConflict)
	case errors.Is(err, accountdelete.ErrOwnerSuspended):
		httpError(w, accountdelete.ErrOwnerSuspended.Error(), http.StatusConflict)
	case errors.Is(err, accountdelete.ErrTargetNotEligible):
		httpError(w, accountdelete.ErrTargetNotEligible.Error(), http.StatusConflict)
	case errors.Is(err, accountdelete.ErrOrgNotFound), errors.Is(err, accountdelete.ErrNotAccountableOwner):
		httpError(w, accountdelete.ErrOrgNotFound.Error(), http.StatusNotFound)
	default:
		log.Printf("ERROR: hand over a stuck deletion's org: %v", err)
		httpError(w, "the hand over failed", http.StatusInternalServerError)
	}
}
