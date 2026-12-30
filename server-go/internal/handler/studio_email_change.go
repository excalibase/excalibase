package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A Studio account moves to a new address in two steps (EXC-988): the new
// address gets a link that works only while signed in as the account that
// asked, which stops anyone moving their own account onto someone else's
// address and so catching that person's "Sign in with Google". Once moved, the
// old address gets a notice whose link undoes the move for 72 hours.

type emailChangeBody struct {
	NewEmail     string `json:"newEmail"`
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
}

type emailChangeTokenBody struct {
	Token string `json:"token"`
}

const (
	msgEmailChangeLinkInvalid = "the link is invalid or has expired"
	jsonPending               = "pending"
	jsonNewEmail              = "newEmail"
)

func pendingView(change *domain.StudioEmailChange) map[string]any {
	if change == nil {
		return map[string]any{jsonPending: nil}
	}
	return map[string]any{jsonPending: map[string]any{jsonNewEmail: change.NewEmail, jsonExpiresAt: change.ExpiresAt}}
}

// PendingEmailChange serves GET /api/auth/email-change: the caller's open change, if any.
func (h *StudioAccountHandler) PendingEmailChange(w http.ResponseWriter, r *http.Request) {
	user := signedInHuman(w, r)
	if user == nil {
		return
	}
	change, err := h.changes.PendingStudioEmailChange(r.Context(), user.ID, h.now())
	if err != nil {
		studioAccountFailure(w, "read pending change", user.ID, err)
		return
	}
	writeJSON(w, pendingView(change))
}

// CancelEmailChange serves DELETE /api/auth/email-change: the mailed link stops working.
func (h *StudioAccountHandler) CancelEmailChange(w http.ResponseWriter, r *http.Request) {
	user := signedInHuman(w, r)
	if user == nil {
		return
	}
	cancelled, err := h.changes.CancelStudioEmailChange(r.Context(), user.ID)
	if err != nil {
		studioAccountFailure(w, "cancel change", user.ID, err)
		return
	}
	writeJSON(w, map[string]bool{cancelledKey: cancelled})
}

// checkNewAddress refuses what is not an address, the account's own, and what sign-up would refuse.
func (h *StudioAccountHandler) checkNewAddress(w http.ResponseWriter, r *http.Request, user *domain.User, address string) bool {
	if !isValidEmail(address) {
		httpError(w, "enter a valid email address", http.StatusBadRequest)
		return false
	}
	if strings.EqualFold(address, user.Email) {
		httpError(w, "that is already your address", http.StatusBadRequest)
		return false
	}
	if h.policy == nil {
		return true
	}
	if err := h.policy.CheckEmail(r.Context(), address); err != nil {
		writeSignupRefusal(w, err)
		return false
	}
	return true
}

// RequestEmailChange serves POST /api/auth/email-change. Whether another
// account holds the address is never said: both cases file the same change
// and answer the same; only that mailbox is told it already has an account.
func (h *StudioAccountHandler) RequestEmailChange(w http.ResponseWriter, r *http.Request) {
	user := signedInHuman(w, r)
	if user == nil {
		return
	}
	var body emailChangeBody
	if !decodeStudioAccountBody(w, r, &body) {
		return
	}
	if !h.mailer.Available() {
		httpError(w, "changing the address needs outgoing mail, which this install does not have", http.StatusServiceUnavailable)
		return
	}
	address := strings.TrimSpace(body.NewEmail)
	if !h.checkNewAddress(w, r, user, address) || h.refusePasswordless(w, r, user) {
		return
	}
	proof := FreshAuthProof{Password: body.Password, Code: body.Code, RecoveryCode: body.RecoveryCode}
	if _, err := h.fresh.Reauthenticate(r, user, proof); err != nil {
		h.fresh.RefuseReauth(w, err)
		return
	}
	holder, err := h.auth.userStore.FindUserByEmail(r.Context(), address)
	if err != nil {
		studioAccountFailure(w, "look up address", user.ID, err)
		return
	}
	token, hash, err := mintToken()
	if err != nil {
		studioAccountFailure(w, "mint link", user.ID, err)
		return
	}
	now := h.now()
	change := &domain.StudioEmailChange{UserID: user.ID, OldEmail: user.Email, NewEmail: address, RequestedAt: now, ExpiresAt: now.Add(domain.StudioEmailChangeTTL)}
	if err := h.changes.CreateStudioEmailChange(r.Context(), change, hash); err != nil {
		writeEmailChangeError(w, user.ID, err)
		return
	}
	h.audit(r, user.ID, auditActionEmailChangeRequest, "")
	if holder != nil {
		h.mailer.AddressTaken(user.ID, address)
	} else {
		h.mailer.ConfirmNewAddress(user.ID, address, token)
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]any{statusKey: jsonPending, jsonNewEmail: address, jsonExpiresAt: change.ExpiresAt})
}

func writeEmailChangeError(w http.ResponseWriter, userID string, err error) {
	switch {
	case errors.Is(err, storage.ErrStudioEmailChangeTooSoon):
		httpError(w, err.Error(), http.StatusConflict)
	case errors.Is(err, storage.ErrStudioEmailChangeInvalid):
		httpError(w, msgEmailChangeLinkInvalid, http.StatusBadRequest)
	case errors.Is(err, storage.ErrStudioEmailTaken):
		httpError(w, err.Error(), http.StatusConflict)
	default:
		studioAccountFailure(w, "email change", userID, err)
	}
}

func decodeEmailChangeToken(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body emailChangeTokenBody
	if !decodeStudioAccountBody(w, r, &body) {
		return "", false
	}
	if body.Token == "" {
		httpError(w, msgEmailChangeLinkInvalid, http.StatusBadRequest)
		return "", false
	}
	return body.Token, true
}

// ConfirmEmailChange serves POST /api/auth/email-change/confirm. The store
// spends the link only for the signed-in account that asked; any other caller
// gets the same answer as an unknown link and leaves it unspent.
func (h *StudioAccountHandler) ConfirmEmailChange(w http.ResponseWriter, r *http.Request) {
	user := signedInHuman(w, r)
	if user == nil {
		return
	}
	token, ok := decodeEmailChangeToken(w, r)
	if !ok {
		return
	}
	revertToken, revertHash, err := mintToken()
	if err != nil {
		studioAccountFailure(w, "mint undo link", user.ID, err)
		return
	}
	change, err := h.changes.ConfirmStudioEmailChange(r.Context(), user.ID, hashToken(token), revertHash, h.now())
	if err != nil {
		writeEmailChangeError(w, user.ID, err)
		return
	}
	h.audit(r, user.ID, auditActionEmailChange, addressDetails(change))
	h.mailer.AddressChanged(user.ID, change.OldEmail, change.NewEmail, revertToken)
	h.startFreshSession(w, r, user, map[string]any{statusKey: "changed", "email": change.NewEmail})
}

// RevertEmailChange serves POST /api/auth/email-change/revert, the public link
// mailed to the old address. It moves the account back, ends every session and
// access key, and leaves a password nobody knows, so the old mailbox's owner
// sets a new one with "Forgot password".
func (h *StudioAccountHandler) RevertEmailChange(w http.ResponseWriter, r *http.Request) {
	token, ok := decodeEmailChangeToken(w, r)
	if !ok {
		return
	}
	unusable, err := unusablePasswordHash(r.Context())
	if err != nil {
		if errors.Is(err, auth.ErrBusy) {
			writePasswordBusy(w, err)
			return
		}
		studioAccountFailure(w, stepHashPassword, "", err)
		return
	}
	undone, err := h.changes.RevertStudioEmailChange(r.Context(), hashToken(token), unusable, h.now())
	if err != nil {
		writeEmailChangeError(w, "", err)
		return
	}
	change := &undone.Change
	if undone.SecondStepRemoved {
		if err := h.fresh.ForgetSecret(change.UserID); err != nil {
			log.Printf("ERROR: forget the removed second step's secret for %s: %v", safeLog(change.UserID), err)
		}
	}
	h.revokeSDKKeys(r.Context(), undone)
	h.audit(r, change.UserID, auditActionEmailRevert, revertDetails(undone))
	h.mailer.Reverted(change.UserID, undone)
	writeJSON(w, map[string]string{statusKey: "reverted"})
}

// UndoneEmailChange serves GET /api/auth/email-change/undone?offset=&limit=: a page, newest first, of the access
// changes the caller's last undo listed instead of rolling back, with their total; null when there was none lately.
func (h *StudioAccountHandler) UndoneEmailChange(w http.ResponseWriter, r *http.Request) {
	user := signedInHuman(w, r)
	if user == nil {
		return
	}
	page, ok := undoReviewPage(r)
	if !ok {
		httpError(w, "offset must be 0 or more and limit 1 to "+strconv.Itoa(domain.UndoReviewMaxPageSize), http.StatusBadRequest)
		return
	}
	review, err := h.changes.UndoneStudioEmailChange(r.Context(), user.ID, h.now(), page)
	if err != nil {
		studioAccountFailure(w, "read the undo review", user.ID, err)
		return
	}
	writeJSON(w, map[string]any{"undone": review})
}

// The query parameters of a page of the undo review.
const (
	paramOffset = "offset"
	paramLimit  = "limit"
)

// undoReviewPage reads the page of the undo review asked for; none asked for is the first.
func undoReviewPage(r *http.Request) (domain.UndoReviewPage, bool) {
	page := domain.UndoReviewPage{Limit: domain.UndoReviewPageSize}
	query := r.URL.Query()
	if raw := query.Get(paramOffset); raw != "" {
		offset, err := strconv.Atoi(raw)
		if err != nil || offset < 0 {
			return page, false
		}
		page.Offset = offset
	}
	if raw := query.Get(paramLimit); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > domain.UndoReviewMaxPageSize {
			return page, false
		}
		page.Limit = limit
	}
	return page, true
}

// revokeSDKKeys revokes in excalibase-auth the SDK keys the undo took, counting
// each the auth service did not revoke; those stay pending for the sweep.
func (h *StudioAccountHandler) revokeSDKKeys(ctx context.Context, undone *domain.StudioEmailRevert) {
	ctx = context.WithoutCancel(ctx)
	for _, key := range undone.SDKKeys {
		if h.sdkKeys == nil || !h.sdkKeys.Revoke(ctx, key) {
			undone.SDKKeysNotRevoked++
		}
	}
}

// revertDetails names both addresses and what the undo took, for the audit row only.
func revertDetails(undone *domain.StudioEmailRevert) string {
	details, err := json.Marshal(map[string]any{"oldEmail": undone.Change.OldEmail, jsonNewEmail: undone.Change.NewEmail,
		"tokensEnded": undone.TokensEnded, "sshKeysRevoked": undone.SSHKeysRevoked, "serviceAccountKeysRevoked": undone.ServiceAccountKeysRevoked,
		"storageKeysRevoked": undone.StorageKeysRevoked, "deployTokensRevoked": undone.DeployTokensRevoked,
		"invitesDropped": undone.InvitesDropped, "secondStepRemoved": undone.SecondStepRemoved, "membersRemoved": undone.MembersRemoved,
		"sdkKeysRevoked": len(undone.SDKKeys) - undone.SDKKeysNotRevoked, "sdkKeysNotRevoked": undone.SDKKeysNotRevoked,
		"sdkKeyIds": sdkKeyIDs(undone.SDKKeys), "logDrainsRemoved": undone.LogDrainsRemoved, "listed": undone.Listed,
		"ownershipReturned": undone.OwnershipReturned})
	if err != nil {
		return ""
	}
	return string(details)
}

// sdkKeyIDs names each SDK key the undo took as project/key id; never the key itself.
func sdkKeyIDs(keys []domain.SDKKeyMade) []string {
	ids := make([]string, 0, len(keys))
	for _, key := range keys {
		ids = append(ids, key.ProjectID+"/"+strconv.FormatInt(key.KeyID, 10))
	}
	return ids
}

// addressDetails names both addresses for the audit row, and nowhere else.
func addressDetails(change *domain.StudioEmailChange) string {
	details, err := json.Marshal(map[string]string{"oldEmail": change.OldEmail, jsonNewEmail: change.NewEmail})
	if err != nil {
		return ""
	}
	return string(details)
}
