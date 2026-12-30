package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// inviteTTL is how long an invite link stays usable.
const inviteTTL = 7 * 24 * time.Hour

// invitePath is the Studio route an invite link opens. The server hands back
// the path only: Studio prefixes its own origin, which the API cannot know.
const invitePath = "/register"

// errInviteForAnotherAddress refuses an invite presented by an account whose
// address is not the one the invite was issued to.
const errInviteForAnotherAddress = "this invite was issued to a different email address"

func inviteLink(token string) string {
	return invitePath + "?" + url.Values{"invite": {token}}.Encode()
}

func inviteErrorStatus(err error) int {
	switch {
	case errors.Is(err, storage.ErrInviteInvalid):
		return http.StatusBadRequest
	case errors.Is(err, storage.ErrAlreadyOrgMember), errors.Is(err, storage.ErrOrgTakesNoNewPeople):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

func inviteErrorMessage(err error) string {
	switch {
	case errors.Is(err, storage.ErrInviteInvalid):
		return storage.ErrInviteInvalid.Error()
	case errors.Is(err, storage.ErrAlreadyOrgMember):
		return storage.ErrAlreadyOrgMember.Error()
	case errors.Is(err, storage.ErrOrgTakesNoNewPeople):
		return storage.ErrOrgTakesNoNewPeople.Error()
	default:
		log.Printf("ERROR: invite: %v", err)
		return "failed to accept invite"
	}
}

const (
	errInviteBeyondSender = "you cannot invite somebody with more rights than you have; choose a lower role, or ask an owner"
	errInviteNotAllowed   = "you may no longer invite people to this organization; ask an owner"
)

// createInviteLink files a pending invite and answers with its one-time link.
// Only the token's hash is stored, so the link cannot be shown again; inviting
// the same address again issues a fresh one.
func (h *OrgHandler) createInviteLink(w http.ResponseWriter, r *http.Request, orgID, email, role string) {
	if err := h.orgGuard.CheckOrg(r.Context(), orgID); err != nil {
		overbreak.NothingRan(w)
		writeOrgGuardError(w, err)
		return
	}
	token, hash, err := mintToken()
	if err != nil {
		httpError(w, "failed to create invite", http.StatusInternalServerError)
		return
	}
	expires := time.Now().Add(inviteTTL)
	inviter := auth.GetUser(r.Context())
	if err := h.orgStore.CreatePendingInvite(r.Context(), &domain.PendingInvite{
		OrgID: orgID, Email: email, Role: role, InvitedBy: inviter.ID,
		TokenHash: hash, ExpiresAt: &domain.FlexTime{Time: expires},
	}); errors.Is(err, storage.ErrBeyondActor) {
		httpError(w, errInviteBeyondSender, http.StatusForbidden)
		return
	} else if errors.Is(err, storage.ErrActorNotAllowed) {
		httpError(w, errInviteNotAllowed, http.StatusForbidden)
		return
	} else if err != nil {
		httpError(w, "failed to create invite", http.StatusInternalServerError)
		return
	}
	emailed := h.mailInvite(r, orgID, email, inviter.Email, role, token)
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, map[string]any{
		"status":     "pending",
		"inviteLink": inviteLink(token),
		"expiresAt":  expires.UTC(),
		"emailed":    emailed,
	})
}

// AcceptInvite joins the signed-in caller to the org an invite token names.
// The token is the credential; it is spent on success.
func (h *OrgHandler) AcceptInvite(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Token == "" {
		httpError(w, "token required", http.StatusBadRequest)
		return
	}
	hash := hashToken(body.Token)
	invite, err := h.orgStore.FindPendingInviteByToken(r.Context(), hash, time.Now())
	if err != nil {
		httpError(w, inviteErrorMessage(err), inviteErrorStatus(err))
		return
	}
	if err := h.orgGuard.CheckOrg(r.Context(), invite.OrgID); err != nil {
		overbreak.NothingRan(w)
		writeOrgGuardError(w, err)
		return
	}
	if user.EmailVerifiedAt == nil || !strings.EqualFold(invite.Email, user.Email) {
		httpError(w, errInviteForAnotherAddress, http.StatusForbidden)
		return
	}
	inv, err := h.orgStore.AcceptPendingInvite(r.Context(), hash, user.ID, time.Now())
	if err != nil {
		httpError(w, inviteErrorMessage(err), inviteErrorStatus(err))
		return
	}
	writeJSON(w, map[string]string{"orgId": inv.OrgID, "role": inv.Role})
}

// checkRegistrationInvite validates an invite token before any account is
// created. Without one, only the first registration or open mode may proceed:
// an email that matches a pending invite grants nothing on its own. It reports
// false once it has answered.
func (h *AuthHandler) checkRegistrationInvite(ctx context.Context, w http.ResponseWriter, token, address string, firstUser bool) (string, bool) {
	if token == "" {
		if h.inviteOnly && !firstUser {
			httpError(w, "registration is invite-only", http.StatusForbidden)
			return "", false
		}
		return "", true
	}
	if h.orgStore == nil {
		httpError(w, storage.ErrInviteInvalid.Error(), http.StatusBadRequest)
		return "", false
	}
	hash := hashToken(token)
	invite, err := awaited(ctx, func(ctx context.Context) (*domain.PendingInvite, error) {
		return h.orgStore.FindPendingInviteByToken(ctx, hash, time.Now())
	})
	if err != nil {
		overbreak.NothingRan(w)
		writeReadRefusal(w, err, http.StatusBadRequest, storage.ErrInviteInvalid.Error(), storage.ErrInviteInvalid)
		return "", false
	}
	if !strings.EqualFold(invite.Email, address) {
		httpError(w, errInviteForAnotherAddress, http.StatusForbidden)
		return "", false
	}
	if err := h.orgGuard.CheckOrg(ctx, invite.OrgID); err != nil {
		overbreak.NothingRan(w)
		writeOrgGuardError(w, err)
		return "", false
	}
	return hash, true
}
