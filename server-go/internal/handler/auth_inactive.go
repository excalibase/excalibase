package handler

import (
	"context"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DeletionQueue tells whether a switched-off account is off for a deletion,
// and whether it can still be kept; a suspension wins when both hold.
type DeletionQueue interface {
	AwaitingDeletion(ctx context.Context, userID string) (accountdelete.PendingKind, error)
}

// SetDeletionQueue lets a sign-in refusal tell a pending deletion from a suspension.
func (h *AuthHandler) SetDeletionQueue(queue DeletionQueue) { h.deletionQueue = queue }

const msgSignInFailed = "sign-in failed"

type inactiveAccount struct {
	message string // the password form's sentence
	oauth   signInRefusal
}

var (
	suspendedAccount = inactiveAccount{message: "this account is suspended", oauth: "account_conflict"}
	leavingAccount   = inactiveAccount{
		message: "this account is waiting to be deleted. To keep it, use the cancel link in the email we sent you",
		oauth:   "deletion_pending",
	}
	goingAccount = inactiveAccount{message: "this account is being deleted", oauth: "deletion_running"}
)

// inactiveReason is why a switched-off account cannot sign in. Every sign-in
// that meets one asks here.
func (h *AuthHandler) inactiveReason(ctx context.Context, user *domain.User) (inactiveAccount, error) {
	if h.deletionQueue == nil {
		return suspendedAccount, nil
	}
	pending, err := h.deletionQueue.AwaitingDeletion(ctx, user.ID)
	switch {
	case err != nil || pending == accountdelete.NotPending:
		return suspendedAccount, err
	case pending == accountdelete.PendingCancellable:
		return leavingAccount, nil
	}
	return goingAccount, nil
}

func (h *AuthHandler) refuseInactive(w http.ResponseWriter, r *http.Request, user *domain.User) {
	reason, err := h.inactiveReason(r.Context(), user)
	if err != nil {
		log.Printf("ERROR: sign-in of switched-off account %s: %v", user.ID, err)
		httpError(w, msgSignInFailed, http.StatusInternalServerError)
		return
	}
	httpError(w, reason.message, http.StatusForbidden)
}
