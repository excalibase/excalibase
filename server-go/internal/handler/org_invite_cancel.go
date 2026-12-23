package handler

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	errInviteNotFound     = "invite not found"
	actionOrgInviteCancel = "org.invite_cancel"
)

// CancelPendingInvite takes back a sent invite; its link stops working at
// once. Someone outside the org is told the org does not exist, a member who may
// not invite is refused, and an id the org does not hold is not found.
func (h *OrgHandler) CancelPendingInvite(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	orgID := chi.URLParam(r, keyOrgID)
	id, err := strconv.ParseInt(chi.URLParam(r, "inviteId"), 10, 64)
	if !h.hasOrgPermission(r, orgID, user.ID, authz.IAMInviteMember) {
		h.denyOrgAction(w, r, orgID, user.ID, errInsufficientPerms)
		return
	}
	if err != nil {
		httpError(w, errInviteNotFound, http.StatusNotFound)
		return
	}
	switch err := h.orgStore.DeletePendingInvite(r.Context(), orgID, id); {
	case errors.Is(err, storage.ErrInviteInvalid):
		httpError(w, errInviteNotFound, http.StatusNotFound)
	case err != nil:
		log.Printf("ERROR: cancel invite %d of org %s: %v", id, orgID, err)
		httpError(w, "failed to cancel the invite", http.StatusInternalServerError)
	default:
		h.recordInviteCancel(r, user.ID, orgID, id)
		writeJSON(w, map[string]string{statusKey: cancelledKey})
	}
}

func (h *OrgHandler) recordInviteCancel(r *http.Request, actorID, orgID string, inviteID int64) {
	if h.audit == nil {
		return
	}
	err := h.audit.LogAudit(r.Context(), &domain.AuditEntry{
		UserID:     actorID,
		Action:     actionOrgInviteCancel,
		Resource:   "org",
		ResourceID: orgID,
		Details:    fmt.Sprintf("invite=%d", inviteID),
		IPAddress:  clientIP(r),
	})
	if err != nil {
		log.Printf("ERROR: audit %s %s: %v", actionOrgInviteCancel, orgID, err)
	}
}
