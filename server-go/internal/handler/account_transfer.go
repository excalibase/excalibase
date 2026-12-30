package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

type transferBody struct {
	UserID       string `json:"userId"`
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
}

// TransferOwnership makes another active member of the org its accountable owner, and an Owner. Only
// the accountable owner may, with the password again (and the second step);
// an account with no password sets one first. Audited, and both people are mailed.
func (h *AccountDeleteHandler) TransferOwnership(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body transferBody
	if !decodeAccountDeleteBody(w, r, &body) {
		return
	}
	if body.UserID == "" {
		httpError(w, "name the member to hand the organization to", http.StatusBadRequest)
		return
	}
	if h.fresh == nil || h.ownership == nil {
		httpError(w, "ownership transfer is unavailable", http.StatusServiceUnavailable)
		return
	}
	byEmail, err := h.fresh.Reauthenticate(r, user, FreshAuthProof{Password: body.Password, Code: body.Code, RecoveryCode: body.RecoveryCode})
	if err != nil {
		h.fresh.RefuseReauth(w, err)
		return
	}
	if byEmail {
		httpError(w, transferNeedsPassword, http.StatusForbidden)
		return
	}
	orgID := chi.URLParam(r, iamOrgParam)
	moved, err := h.ownership.TransferOwnership(r.Context(), orgID, user.ID, body.UserID)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	h.auditTransfer(r, user.ID, moved, map[string]string{"to": body.UserID})
	if h.notifier != nil {
		h.notifier.OwnershipTransferred(moved)
	}
	writeJSON(w, map[string]string{statusKey: "transferred", iamOrgParam: moved.OrgID, ownerIDKey: body.UserID})
}

// ownershipHeldText says why a transfer is held back and from when it works.
func ownershipHeldText(until time.Time) string {
	return "Your password, email or two-step sign-in changed recently. To protect the organization, you can transfer ownership from " +
		until.UTC().Format("2 January 2006, 15:04") + " UTC."
}

func writeTransferError(w http.ResponseWriter, err error) {
	var held *accountdelete.OwnershipHeldError
	switch {
	case errors.As(err, &held):
		httpError(w, ownershipHeldText(held.Until), http.StatusConflict)
	case errors.Is(err, credgen.ErrStale):
		httpError(w, staleSignIn, http.StatusUnauthorized)
	case errors.Is(err, accountdelete.ErrNotAccountableOwner):
		httpError(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, accountdelete.ErrTargetNotEligible):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, accountdelete.ErrOrgNotFound):
		httpError(w, err.Error(), http.StatusNotFound)
	default:
		log.Printf("ERROR: transfer org ownership: %v", err)
		httpError(w, "ownership transfer failed", http.StatusInternalServerError)
	}
}

func (h *AccountDeleteHandler) auditTransfer(r *http.Request, actorID string, moved *accountdelete.Transfer, what map[string]string) {
	if h.audit == nil {
		return
	}
	now := time.Now()
	details, err := json.Marshal(what)
	if err != nil {
		log.Printf(auditFailureFormat, auditActionTransfer, actorID, err)
		return
	}
	entry := &domain.AuditEntry{UserID: actorID, Action: auditActionTransfer, Resource: auditResourceOrg, ResourceID: moved.OrgID,
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, auditActionTransfer, actorID, err)
	}
}
