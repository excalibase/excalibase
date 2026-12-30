package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// A Studio account changes its own password and address while signed in
// (EXC-988). Both ask for the password again and, with two-step sign-in on, a
// code; an account that holds no password is sent to the emailed reset link.

const (
	studioAccountBodyLimit         = 8 * 1024
	auditActionPasswordChange      = "studio_account.password_change"
	auditActionEmailChangeRequest  = "studio_account.email_change_request"
	auditActionEmailChange         = "studio_account.email_change"
	auditActionEmailRevert         = "studio_account.email_revert"
	codeUseResetLink               = "use_reset_link"
	msgStudioAccountInvalidRequest = "invalid request"
	msgAuthRequired                = "auth required"
	stepHashPassword               = "hash password"
	sessionNameLogin               = "login"
	routeEmailChange               = "/email-change"
	jsonErrorField                 = outcomeError
)

// emailPolicy refuses addresses sign-up would refuse (disposable, no mail).
type emailPolicy interface {
	CheckEmail(ctx context.Context, address string) error
}

// accountFreshAuth proves the person again, and forgets the sealed secret of a
// second step an undo removed.
type accountFreshAuth interface {
	freshAuth
	ForgetSecret(userID string) error
}

// StudioAccountHandler serves a signed-in person's own password and address changes.
type StudioAccountHandler struct {
	auth    *AuthHandler
	fresh   accountFreshAuth
	changes storage.StudioEmailChangeStore
	mailer  *StudioAccountMailer
	policy  emailPolicy
	sdkKeys *SDKKeyRevokes
	now     func() time.Time
}

// SDKKeyRevoker revokes an SDK key in excalibase-auth, which keeps them.
type SDKKeyRevoker interface {
	Revoke(ctx context.Context, orgSlug, projectID string, keyID int64) error
}

// StudioAccountLimits are the gates the mount puts in front of the routes:
// SignedIn on every route but the undo, Change on the two that check a
// password, Confirm on the confirm link and Undo on the public undo link.
type StudioAccountLimits struct {
	SignedIn []func(http.Handler) http.Handler
	Change   func(http.Handler) http.Handler
	Confirm  func(http.Handler) http.Handler
	Undo     func(http.Handler) http.Handler
}

func orPass(limit func(http.Handler) http.Handler) func(http.Handler) http.Handler {
	if limit == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return limit
}

func NewStudioAccountHandler(authH *AuthHandler, fresh accountFreshAuth, changes storage.StudioEmailChangeStore, mailer *StudioAccountMailer) *StudioAccountHandler {
	return &StudioAccountHandler{auth: authH, fresh: fresh, changes: changes, mailer: mailer, now: time.Now}
}

// SetEmailPolicy wires the sign-up address rules a new address must pass; nil checks none.
func (h *StudioAccountHandler) SetEmailPolicy(policy emailPolicy) { h.policy = policy }

// SetSDKKeys wires how an undo revokes the SDK keys it took in excalibase-auth; nil revokes none,
// the undo's mail names those keys as not revoked, and they stay pending on the ledger.
func (h *StudioAccountHandler) SetSDKKeys(revokes *SDKKeyRevokes) { h.sdkKeys = revokes }

// Routes mounts under /api/auth.
func (h *StudioAccountHandler) Routes(r chi.Router, limits StudioAccountLimits) {
	r.Group(func(r chi.Router) {
		r.Use(limits.SignedIn...)
		r.With(orPass(limits.Change)).Post("/password", h.ChangePassword)
		r.Get(routeEmailChange, h.PendingEmailChange)
		r.With(orPass(limits.Change)).Post(routeEmailChange, h.RequestEmailChange)
		r.Delete(routeEmailChange, h.CancelEmailChange)
		r.Get(routeEmailChange+"/undone", h.UndoneEmailChange)
		r.With(orPass(limits.Confirm)).Post(routeEmailChange+"/confirm", h.ConfirmEmailChange)
	})
	r.With(orPass(limits.Undo)).Post(routeEmailChange+"/revert", h.RevertEmailChange)
}

type passwordChangeBody struct {
	CurrentPassword  string `json:"currentPassword"`
	NewPassword      string `json:"newPassword"`
	Code             string `json:"code"`
	RecoveryCode     string `json:"recoveryCode"`
	RevokeAccessKeys bool   `json:"revokeAccessKeys"`
}

func decodeStudioAccountBody(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, studioAccountBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		httpError(w, msgStudioAccountInvalidRequest, http.StatusBadRequest)
		return false
	}
	return true
}

// signedInHuman is the caller of a signed-in route; a service principal has no password or address to change.
func signedInHuman(w http.ResponseWriter, r *http.Request) *domain.User {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, msgAuthRequired, http.StatusUnauthorized)
		return nil
	}
	if user.IsService() {
		httpError(w, "a service account has no password or address to change", http.StatusForbidden)
		return nil
	}
	return user
}

// refusePasswordless answers true, having refused, for an account that holds no password:
// it sets one with the emailed reset link, the flow that proves its mailbox.
func (h *StudioAccountHandler) refusePasswordless(w http.ResponseWriter, r *http.Request, user *domain.User) bool {
	byEmail, err := h.fresh.ConfirmsByEmail(r.Context(), user.ID)
	if err != nil {
		log.Printf("ERROR: passwordless mark for %s: %v", safeLog(user.ID), err)
		httpError(w, msgInternalError, http.StatusInternalServerError)
		return true
	}
	if byEmail {
		writeJSONStatus(w, http.StatusConflict, map[string]any{jsonErrorField: "this account has no password yet; set one with the emailed reset link first",
			"code": codeUseResetLink, statusKey: http.StatusConflict})
	}
	return byEmail
}

// ChangePassword serves POST /api/auth/password.
func (h *StudioAccountHandler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	user := signedInHuman(w, r)
	if user == nil {
		return
	}
	var body passwordChangeBody
	if !decodeStudioAccountBody(w, r, &body) {
		return
	}
	// Before the password and the code: a typo must not spend a one-time code.
	weakness := isValidPassword(body.NewPassword)
	if weakness != "" {
		httpError(w, weakness, http.StatusBadRequest)
		return
	}
	if h.refusePasswordless(w, r, user) {
		return
	}
	proof := FreshAuthProof{Password: body.CurrentPassword, Code: body.Code, RecoveryCode: body.RecoveryCode}
	if _, err := h.fresh.Reauthenticate(r, user, proof); err != nil {
		h.fresh.RefuseReauth(w, err)
		return
	}
	hashed, err := auth.HashPassword(r.Context(), body.NewPassword)
	if err != nil {
		if errors.Is(err, auth.ErrBusy) {
			writePasswordBusy(w, err)
			return
		}
		studioAccountFailure(w, stepHashPassword, user.ID, err)
		return
	}
	generation, err := h.auth.userStore.ChangeUserPassword(r.Context(), user.ID, hashed, user.CredentialGeneration)
	if errors.Is(err, credgen.ErrStale) {
		httpError(w, staleSignIn, http.StatusUnauthorized)
		return
	}
	if err != nil {
		studioAccountFailure(w, "update password", user.ID, err)
		return
	}
	// After the update, so a sign-in with the old password in between is ended too.
	revoked, err := auth.EndCredentials(r.Context(), h.auth.tokenStore, user.ID, auth.CredentialSweep{AccessKeys: body.RevokeAccessKeys})
	if err != nil {
		writeSweepFailure(w, "password changed", user.ID, err)
		return
	}
	h.audit(r, user.ID, auditActionPasswordChange, "")
	h.mailer.PasswordChanged(user, clientIP(r))
	changed := *user
	changed.CredentialGeneration = generation
	h.startFreshSession(w, r, &changed, map[string]any{statusKey: "changed", "accessTokensRevoked": revoked})
}

// startFreshSession gives this browser a new session after every old one was
// ended, so a copy of the cookie the change was made from is worth nothing.
func (h *StudioAccountHandler) startFreshSession(w http.ResponseWriter, r *http.Request, user *domain.User, answer map[string]any) {
	raw, expiry, err := h.auth.startSession(r, w, user, sessionNameLogin)
	if err != nil {
		log.Printf("ERROR: new session for %s after an account change: %v", safeLog(user.ID), err)
		clearSessionCookie(w)
		httpError(w, "the change is saved, but a new session could not be started; sign in again", http.StatusInternalServerError)
		return
	}
	answer[jsonExpiresAt] = expiry
	if r.Header.Get(ReturnSessionTokenHeader) == "true" {
		answer["token"] = raw
	}
	writeJSON(w, answer)
}

// writeSweepFailure answers a change that was saved while some credentials could not be ended.
func writeSweepFailure(w http.ResponseWriter, what, userID string, err error) {
	log.Printf("ERROR: end credentials for %s after an account change: %v", safeLog(userID), err)
	msg := what + ", but other sessions could not be signed out; reset your password with \"Forgot password\" to sign them out"
	if errors.Is(err, auth.ErrAccessTokensNotEnded) {
		msg = what + " and sessions signed out, but some access keys could not be revoked; revoke them on the access keys page"
	}
	clearSessionCookie(w)
	middleware.KeepAnswer(w)
	httpError(w, msg, http.StatusInternalServerError)
}

func studioAccountFailure(w http.ResponseWriter, step, userID string, err error) {
	log.Printf("ERROR: studio account %s for %s: %v", step, safeLog(userID), err)
	httpError(w, msgInternalError, http.StatusInternalServerError)
}

// audit records an account change; details never hold a password or a link.
func (h *StudioAccountHandler) audit(r *http.Request, userID, action, details string) {
	if h.auth.auditLog == nil {
		return
	}
	now := h.now()
	entry := &domain.AuditEntry{UserID: userID, Action: action, Resource: auditResourceUser, ResourceID: userID,
		Details: details, IPAddress: clientIP(r), Timestamp: &now}
	if err := h.auth.auditLog.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, action, safeLog(userID), err)
	}
}
