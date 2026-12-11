package handler

import (
	"context"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/go-chi/chi/v5"
)

// adminAccountDeleter is the account-deletion service as the platform admin's delete uses it.
type adminAccountDeleter interface {
	AdminDelete(ctx context.Context, userID, adminID string) (*accountdelete.Outcome, error)
}

// SetAccountDeleter wires the deletion service; without it an admin delete answers 503.
func (h *AuthHandler) SetAccountDeleter(deleter adminAccountDeleter) { h.accountDeleter = deleter }

// DeleteUser is the platform admin's delete. It goes through the same service
// as an account holder's own request, with no grace for the account: its
// credentials end now, the projects of orgs it owned alone get the project
// grace period, and the account goes once they are gone (EXC-989). A plain
// row delete answered 500 for every org owner.
func (h *AuthHandler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	if h.accountDeleter == nil {
		httpError(w, "account deletion is unavailable", http.StatusServiceUnavailable)
		return
	}
	userID := chi.URLParam(r, paramMemberID)
	adminID := ""
	if admin := auth.GetUser(r.Context()); admin != nil {
		adminID = admin.ID
	}
	outcome, err := h.accountDeleter.AdminDelete(r.Context(), userID, adminID)
	if err != nil {
		writeAccountDeletionError(w, "admin delete", err)
		return
	}
	if !outcome.Deleted {
		log.Printf("account %s switched off; it goes once the projects of its orgs are deleted", safeLog(userID))
		writeJSONStatus(w, http.StatusAccepted, map[string]string{statusKey: statusPendingDeletion, "detail": "the projects of the orgs it owned alone are being deleted first"})
		return
	}
	writeJSON(w, map[string]string{statusKey: statusDeleted})
}
