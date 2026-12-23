package handler

import (
	"context"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

// The delete-now choice of an account's own deletion (EXC-1111c). At the start it rides on the signed-in request;
// during the 7 days the account is switched off, so the mailed cancel page asks on a public route, where the mailed
// token names the account and the holder's password (and second step) is checked again. An account with no
// password is sent a second link instead.

const opDeleteNow = "delete now"

// accountDeleteNower is what the delete-now route of the grace period needs from the deletion service.
type accountDeleteNower interface {
	PendingAccount(ctx context.Context, cancelToken string) (string, error)
	StartDeleteNowConfirm(ctx context.Context, cancelToken string) error
	DeleteNowWithPassword(ctx context.Context, cancelToken string) (*accountdelete.Outcome, error)
	DeleteNowWithLink(ctx context.Context, confirmToken string) (*accountdelete.Outcome, error)
}

// deletionUsers finds the account a pending deletion belongs to; the account is switched off, so only by id.
type deletionUsers interface {
	FindUserByID(ctx context.Context, id string) (*domain.User, error)
}

type accountDeleteNowRequest struct {
	// Token is the mailed cancel token; ConfirmToken is the token of the second mailed link instead.
	Token        string `json:"token"`
	ConfirmToken string `json:"confirmToken"`
	ConfirmNow   string `json:"confirmNow"`
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
	// Check asks only whether the account can still be mailed, for the page to say before the button.
	Check bool `json:"check"`
}

// typedDeleteNow is the words that say the person means it; case and spacing around them do not matter.
func typedDeleteNow(typed string) bool {
	return strings.EqualFold(strings.Join(strings.Fields(typed), " "), accountdelete.DeleteNowWords)
}

// deleteNowDuringGrace serves POST /api/auth/account/delete/now.
func (h *AccountDeleteHandler) deleteNowDuringGrace(w http.ResponseWriter, r *http.Request) {
	var body accountDeleteNowRequest
	if !decodeAccountDeleteBody(w, r, &body) {
		return
	}
	// First, so a request that asks only never deletes, whatever else it carries.
	if body.Check {
		h.deleteNowCheck(w, r, body.Token)
		return
	}
	if body.ConfirmToken != "" {
		h.deleteNowWithLink(w, r, body.ConfirmToken)
		return
	}
	// Before the token and the password: a typo must not spend a one-time code or a guess.
	if !typedDeleteNow(body.ConfirmNow) {
		httpError(w, accountDeleteNowTyped, http.StatusBadRequest)
		return
	}
	user, ok := h.accountOfToken(w, r, body.Token)
	if !ok {
		return
	}
	byEmail, err := h.fresh.Reauthenticate(r, user, FreshAuthProof{Password: body.Password, Code: body.Code, RecoveryCode: body.RecoveryCode})
	if err != nil {
		h.fresh.RefuseReauth(w, err)
		return
	}
	// An address already made unreadable (day 9) takes no second link; the holder's own link is the proof left.
	if byEmail && !emailhash.IsHashed(user.Email) {
		if err := h.svc.StartDeleteNowConfirm(r.Context(), body.Token); err != nil {
			writeAccountDeletionError(w, "start delete now", err)
			return
		}
		writeJSONStatus(w, http.StatusAccepted, map[string]string{statusKey: statusConfirmByEmail})
		return
	}
	if _, err := h.svc.DeleteNowWithPassword(r.Context(), body.Token); err != nil {
		writeAccountDeletionError(w, opDeleteNow, err)
		return
	}
	writeJSON(w, map[string]string{statusKey: statusDeletingNow})
}

// deleteNowCheck tells the holder of a working cancel token whether mail can still reach the account.
func (h *AccountDeleteHandler) deleteNowCheck(w http.ResponseWriter, r *http.Request, token string) {
	user, ok := h.accountOfToken(w, r, token)
	if !ok {
		return
	}
	writeJSON(w, map[string]bool{"noMail": emailhash.IsHashed(user.Email)})
}

func (h *AccountDeleteHandler) deleteNowWithLink(w http.ResponseWriter, r *http.Request, confirmToken string) {
	if _, err := h.svc.DeleteNowWithLink(r.Context(), confirmToken); err != nil {
		writeAccountDeletionError(w, "delete now by link", err)
		return
	}
	writeJSON(w, map[string]string{statusKey: statusDeletingNow})
}

// accountOfToken reads the account the cancel token names. Every token that does not work answers as the
// cancel route does, so the answer says nothing about which accounts exist.
func (h *AccountDeleteHandler) accountOfToken(w http.ResponseWriter, r *http.Request, token string) (*domain.User, bool) {
	if h.fresh == nil || h.users == nil {
		httpError(w, accountDeleteUnavailable, http.StatusServiceUnavailable)
		return nil, false
	}
	if token == "" {
		writeAccountDeletionError(w, "delete now", accountdelete.ErrTokenInvalid)
		return nil, false
	}
	userID, err := h.svc.PendingAccount(r.Context(), token)
	if err != nil {
		writeAccountDeletionError(w, opDeleteNow, err)
		return nil, false
	}
	user, err := h.users.FindUserByID(r.Context(), userID)
	if err != nil || user == nil {
		if err == nil {
			err = accountdelete.ErrTokenInvalid
		}
		writeAccountDeletionError(w, opDeleteNow, err)
		return nil, false
	}
	return user, true
}
