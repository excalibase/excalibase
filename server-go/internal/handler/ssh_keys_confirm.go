package handler

import (
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

// An account with no password (EXC-966) proves the key like any other, then
// confirms through its mailbox: the add answers 202 and mails a link, and the
// key becomes active only when the signed-in account posts the link's token.

const (
	sshKeyConfirmUnavailable = "the confirmation email cannot be sent; try again later"
	sshKeyConfirmByPassword  = "password"
	sshKeyConfirmByEmail     = "email"
)

type sshKeyConfirmBody struct {
	Token string `json:"token"`
}

// addConfirmation says how this account's adds are confirmed, for Studio to
// show the right form. A mark that cannot be read reads as the stricter way.
func (h *SSHKeysHandler) addConfirmation(r *http.Request, userID string) string {
	if h.fresh == nil {
		return sshKeyConfirmByPassword
	}
	byEmail, err := h.fresh.ConfirmsByEmail(r.Context(), userID)
	if err != nil {
		log.Printf("ERROR: read how %s confirms an ssh key: %v", safeLog(userID), err)
		return sshKeyConfirmByPassword
	}
	if byEmail {
		return sshKeyConfirmByEmail
	}
	return sshKeyConfirmByPassword
}

// addByEmail holds the proven key and mails the link. With no way to mail it
// the add is refused before the challenge is spent.
func (h *SSHKeysHandler) addByEmail(w http.ResponseWriter, r *http.Request, user *domain.User, req sshkeys.AddRequest) {
	if h.notifier == nil || !h.notifier.CanConfirmByEmail() {
		httpError(w, sshKeyConfirmUnavailable, http.StatusServiceUnavailable)
		return
	}
	key, token, err := h.keys.AddPending(r.Context(), req)
	if err != nil {
		h.auditRefusedAdd(r, user.ID, err)
		writeSSHKeyAddError(w, "add", err)
		return
	}
	if err := h.notifier.SendConfirmation(r.Context(), user, key, token); err != nil {
		log.Printf("ERROR: send ssh key confirmation for %s: %v", safeLog(key.ID), err)
		httpError(w, sshKeyConfirmUnavailable, http.StatusServiceUnavailable)
		return
	}
	writeJSONStatus(w, http.StatusAccepted, map[string]any{statusKey: "confirm_by_email", "expiresInMinutes": int(domain.SSHKeyConfirmTTL.Minutes())})
}

func (h *SSHKeysHandler) confirm(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body sshKeyConfirmBody
	if !decodeSSHKeyBody(w, r, &body) {
		return
	}
	key, err := h.keys.Confirm(r.Context(), user.ID, body.Token)
	if err != nil {
		h.auditRefusedAdd(r, user.ID, err)
		writeSSHKeyAddError(w, "confirm", err)
		return
	}
	h.writeAdded(w, r, user, key)
}
