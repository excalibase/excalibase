package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/totp"
	"github.com/go-chi/chi/v5"
)

// Studio two-step sign-in (EXC-14): a TOTP code after the password, for the
// developers and admins who turn it on. Nothing forces an account to.

const (
	studioMFAIssuer       = "Excalibase"
	studioMFAChallengeTTL = 5 * time.Minute
	// studioMFAMaxAttempts wrong codes burn one interim token; studioMFAMaxFailures wrong
	// codes in a row lock the account's second step for studioMFALockFor, whichever
	// token or address they came from.
	studioMFAMaxAttempts = 5
	studioMFAMaxFailures = 5
	studioMFALockFor     = 15 * time.Minute
	studioMFARecoveryN   = 10
	studioMFACookie      = "excali_mfa"
	studioMFABodyLimit   = 4096

	auditActionStudioMFAEnable  = "studio_mfa.enable"
	auditActionStudioMFADisable = "studio_mfa.disable"
	auditActionStudioMFAReset   = "studio_mfa.admin_reset"
	auditActionStudioMFALocked  = "studio_mfa.locked"

	msgMFAInvalidCode   = "invalid code"
	msgMFAInvalidSignIn = "invalid or expired sign-in"
	msgMFAUnavailable   = "two-step sign-in is unavailable; use a recovery code"
)

var (
	errMFACode        = errors.New("code is wrong")
	errMFALocked      = errors.New("second step is locked")
	errMFANotEnrolled = errors.New("two-step sign-in is off")
	errMFAVault       = errors.New("secret is unavailable")
)

// studioMFAVault is the sealed store the TOTP secrets live in, like the
// platform's other secrets.
type studioMFAVault interface {
	Get(path string) (map[string]string, error)
	Put(path string, data map[string]string) error
	Delete(path string) error
}

type StudioMFAHandler struct {
	store storage.StudioMFAStore
	vault studioMFAVault
	auth  *AuthHandler
	now   func() time.Time
}

func NewStudioMFAHandler(store storage.StudioMFAStore, vault studioMFAVault, authHandler *AuthHandler) *StudioMFAHandler {
	return &StudioMFAHandler{store: store, vault: vault, auth: authHandler, now: time.Now}
}

func studioMFAVaultPath(userID string) string { return "studio-mfa/" + userID }

// codeBody is what the second step, confirm and disable take: one TOTP code or one recovery code.
type codeBody struct {
	MFAToken     string `json:"mfaToken"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recoveryCode"`
}

func decodeCodeBody(w http.ResponseWriter, r *http.Request) (codeBody, bool) {
	var body codeBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, studioMFABodyLimit)).Decode(&body); err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return body, false
	}
	return body, true
}

// Challenge is the password step's hand-over: when the account has the second
// step on it mints the interim token and says one is required. The token is
// answered to the caller and set as a cookie, which the OAuth redirect needs.
func (h *StudioMFAHandler) Challenge(ctx context.Context, w http.ResponseWriter, userID string) (string, bool, error) {
	factor, err := h.store.StudioMFA(ctx, userID)
	if err != nil {
		return "", false, err
	}
	if !factor.Enrolled() {
		return "", false, nil
	}
	token := auth.GenerateToken()
	if err := h.store.CreateStudioMFAChallenge(ctx, auth.HashToken(token), userID, h.now().Add(studioMFAChallengeTTL)); err != nil {
		return "", false, err
	}
	http.SetCookie(w, auth.NewCookie(studioMFACookie, token, int(studioMFAChallengeTTL.Seconds()), http.SameSiteStrictMode))
	return token, true, nil
}

// CompleteLogin serves POST /api/auth/login/mfa: the interim token plus a code
// or recovery code opens the session the password alone did not.
func (h *StudioMFAHandler) CompleteLogin(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeCodeBody(w, r)
	if !ok {
		return
	}
	token := body.MFAToken
	if token == "" {
		token, _ = auth.ReadCookie(r, studioMFACookie)
	}
	ctx, now := r.Context(), h.now()
	userID, err := h.store.StudioMFAChallengeUser(ctx, auth.HashToken(token), now)
	if err != nil {
		httpError(w, msgMFAInvalidSignIn, http.StatusUnauthorized)
		return
	}
	if err := h.checkSecondFactor(ctx, r, userID, body, now); err != nil {
		if errors.Is(err, errMFACode) {
			_ = h.store.FailStudioMFAChallenge(ctx, auth.HashToken(token), studioMFAMaxAttempts)
		}
		h.refuse(w, err)
		return
	}
	// Spent only once the code is right, and by one request only.
	if _, err := h.store.ConsumeStudioMFAChallenge(ctx, auth.HashToken(token), now); err != nil {
		httpError(w, msgMFAInvalidSignIn, http.StatusUnauthorized)
		return
	}
	user, err := h.auth.userStore.FindUserByID(ctx, userID)
	if err != nil || user == nil || !user.Active || user.EmailVerifiedAt == nil {
		httpError(w, msgMFAInvalidSignIn, http.StatusUnauthorized)
		return
	}
	raw, expiry, err := h.auth.startSession(ctx, w, user, "login")
	if err != nil {
		httpError(w, "token creation failed", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, auth.NewCookie(studioMFACookie, "", -1, http.SameSiteStrictMode))
	h.auth.recordLogin(r, user)
	writeJSON(w, sessionBody(r, raw, expiry, user))
}

// checkSecondFactor proves a TOTP code or an unused recovery code. A wrong one
// counts toward the lock; a locked factor refuses everything until it runs out.
func (h *StudioMFAHandler) checkSecondFactor(ctx context.Context, r *http.Request, userID string, body codeBody, now time.Time) error {
	factor, err := h.store.StudioMFA(ctx, userID)
	if err != nil {
		return err
	}
	if !factor.Enrolled() {
		return errMFANotEnrolled
	}
	if factor.LockedAt(now) {
		return errMFALocked
	}
	matched, err := h.matchCode(ctx, factor, body, now)
	if err != nil {
		return err
	}
	if !matched {
		return h.countFailure(ctx, r, userID, now)
	}
	return h.store.ClearStudioMFAFailures(ctx, userID)
}

func (h *StudioMFAHandler) matchCode(ctx context.Context, factor *domain.StudioMFA, body codeBody, now time.Time) (bool, error) {
	if body.RecoveryCode != "" {
		return h.store.UseStudioRecoveryCode(ctx, factor.UserID, auth.HashToken(totp.NormaliseRecovery(body.RecoveryCode)), now)
	}
	return h.matchTOTP(ctx, factor, body.Code, now)
}

func (h *StudioMFAHandler) matchTOTP(ctx context.Context, factor *domain.StudioMFA, code string, now time.Time) (bool, error) {
	sealed, err := h.vault.Get(studioMFAVaultPath(factor.UserID))
	if err != nil || sealed["secret"] == "" {
		log.Printf("ERROR: studio mfa secret for %s unreadable: %v", factor.UserID, err)
		return false, errMFAVault
	}
	step, ok := totp.Verify(sealed["secret"], code, now, factor.LastStep)
	if !ok {
		return false, nil
	}
	return h.store.UseStudioMFAStep(ctx, factor.UserID, step)
}

func (h *StudioMFAHandler) countFailure(ctx context.Context, r *http.Request, userID string, now time.Time) error {
	factor, err := h.store.RecordStudioMFAFailure(ctx, userID, now, studioMFAMaxFailures, studioMFALockFor)
	if err != nil {
		return err
	}
	if factor.LockedAt(now) {
		h.auditEntry(r, userID, auditActionStudioMFALocked, userID)
	}
	return errMFACode
}

// refuse answers a failed second factor. The wrong-code answer never says
// whether a lock is near; only a locked factor says to wait.
func (h *StudioMFAHandler) refuse(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errMFACode), errors.Is(err, errMFANotEnrolled):
		httpError(w, msgMFAInvalidCode, http.StatusUnauthorized)
	case errors.Is(err, errMFALocked):
		w.Header().Set(headerRetryAfter, strconv.Itoa(int(studioMFALockFor.Seconds())))
		httpError(w, "too many failed attempts; try again later", http.StatusTooManyRequests)
	case errors.Is(err, errMFAVault):
		httpError(w, msgMFAUnavailable, http.StatusServiceUnavailable)
	default:
		log.Printf("ERROR: studio mfa: %v", err)
		httpError(w, msgInternalError, http.StatusInternalServerError)
	}
}

// refuseInSession answers a failed step on a route the person reaches already
// signed in. A wrong code is a 400 there: Studio treats every 401 as an ended
// session and signs the person out.
func (h *StudioMFAHandler) refuseInSession(w http.ResponseWriter, err error) {
	if errors.Is(err, errMFACode) {
		httpError(w, msgMFAInvalidCode, http.StatusBadRequest)
		return
	}
	h.refuse(w, err)
}

// Status serves GET /api/auth/mfa: whether the signed-in account has the second step on.
func (h *StudioMFAHandler) Status(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	factor, err := h.store.StudioMFA(r.Context(), user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	writeJSON(w, map[string]bool{"enabled": factor.Enrolled()})
}

// Enroll serves POST /api/auth/mfa/enroll: a fresh secret, sealed in the vault, for the QR code.
func (h *StudioMFAHandler) Enroll(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if err := h.store.BeginStudioMFA(r.Context(), user.ID); err != nil {
		if errors.Is(err, storage.ErrStudioMFAEnrolled) {
			httpError(w, "two-step sign-in is already on", http.StatusConflict)
			return
		}
		h.refuse(w, err)
		return
	}
	secret, err := totp.NewSecret()
	if err != nil {
		h.refuse(w, err)
		return
	}
	if err := h.vault.Put(studioMFAVaultPath(user.ID), map[string]string{"secret": secret}); err != nil {
		log.Printf("ERROR: studio mfa secret for %s not stored: %v", user.ID, err)
		httpError(w, msgMFAUnavailable, http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, map[string]string{"secret": secret, "otpauthUri": totp.URI(studioMFAIssuer, user.Email, secret)})
}

// ConfirmEnrollment serves POST /api/auth/mfa/enroll/confirm: the first code
// turns the step on and the recovery codes are shown this once.
func (h *StudioMFAHandler) ConfirmEnrollment(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeCodeBody(w, r)
	if !ok {
		return
	}
	ctx, now, user := r.Context(), h.now(), auth.GetUser(r.Context())
	factor, err := h.store.StudioMFA(ctx, user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if factor == nil || factor.Enrolled() {
		httpError(w, "start two-step set-up first", http.StatusConflict)
		return
	}
	if factor.LockedAt(now) {
		h.refuse(w, errMFALocked)
		return
	}
	step, err := h.confirmingStep(factor, body.Code, now)
	if err != nil {
		if errors.Is(err, errMFACode) {
			err = h.countFailure(ctx, r, user.ID, now)
		}
		h.refuseInSession(w, err)
		return
	}
	codes, err := totp.NewRecoveryCodes(studioMFARecoveryN)
	if err != nil {
		h.refuse(w, err)
		return
	}
	hashes := make([]string, len(codes))
	for i, code := range codes {
		hashes[i] = auth.HashToken(code)
	}
	if err := h.store.ConfirmStudioMFA(ctx, user.ID, step, hashes, now); err != nil {
		h.refuse(w, err)
		return
	}
	h.auditEntry(r, user.ID, auditActionStudioMFAEnable, user.ID)
	writeJSON(w, map[string]any{"enabled": true, "recoveryCodes": codes})
}

func (h *StudioMFAHandler) confirmingStep(factor *domain.StudioMFA, code string, now time.Time) (int64, error) {
	sealed, err := h.vault.Get(studioMFAVaultPath(factor.UserID))
	if err != nil || sealed["secret"] == "" {
		log.Printf("ERROR: studio mfa secret for %s unreadable: %v", factor.UserID, err)
		return 0, errMFAVault
	}
	step, ok := totp.Verify(sealed["secret"], code, now, 0)
	if !ok {
		return 0, errMFACode
	}
	return step, nil
}

// Disable serves POST /api/auth/mfa/disable and needs a current code or a recovery code.
func (h *StudioMFAHandler) Disable(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeCodeBody(w, r)
	if !ok {
		return
	}
	if body.Code == "" && body.RecoveryCode == "" {
		httpError(w, "a code or a recovery code is required", http.StatusBadRequest)
		return
	}
	user := auth.GetUser(r.Context())
	if err := h.checkSecondFactor(r.Context(), r, user.ID, body, h.now()); err != nil {
		if errors.Is(err, errMFANotEnrolled) {
			httpError(w, "two-step sign-in is not on", http.StatusConflict)
			return
		}
		h.refuseInSession(w, err)
		return
	}
	if err := h.Forget(r.Context(), user.ID); err != nil {
		h.refuse(w, err)
		return
	}
	h.auditEntry(r, user.ID, auditActionStudioMFADisable, user.ID)
	writeJSON(w, map[string]bool{"enabled": false})
}

// AdminReset serves POST /api/auth/users/{userId}/mfa/reset: an admin clears
// another account's second step, for the person who lost the device and the
// recovery codes. The admin's own account goes through Disable, which asks for a code.
func (h *StudioMFAHandler) AdminReset(w http.ResponseWriter, r *http.Request) {
	targetID := chi.URLParam(r, "userId")
	admin := auth.GetUser(r.Context())
	if admin == nil || admin.ID == targetID {
		httpError(w, "use the account security page to turn off your own two-step sign-in", http.StatusForbidden)
		return
	}
	target, err := h.auth.userStore.FindUserByID(r.Context(), targetID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if target == nil {
		httpError(w, "user not found", http.StatusNotFound)
		return
	}
	if err := h.Forget(r.Context(), targetID); err != nil {
		h.refuse(w, err)
		return
	}
	h.auditEntry(r, admin.ID, auditActionStudioMFAReset, targetID)
	writeJSON(w, map[string]string{"status": "reset", "userId": targetID})
}

// Forget removes an account's second step: the factor, its codes and the sealed secret.
func (h *StudioMFAHandler) Forget(ctx context.Context, userID string) error {
	if err := h.store.RemoveStudioMFA(ctx, userID); err != nil {
		return err
	}
	return h.vault.Delete(studioMFAVaultPath(userID))
}

func (h *StudioMFAHandler) auditEntry(r *http.Request, actor, action, target string) {
	if h.auth.auditLog == nil {
		return
	}
	now := h.now()
	err := h.auth.auditLog.LogAudit(r.Context(), &domain.AuditEntry{
		UserID: actor, Action: action, Resource: auditResourceUser, ResourceID: target, IPAddress: clientIP(r), Timestamp: &now,
	})
	if err != nil {
		log.Printf("ERROR: audit %s for %s: %v", action, target, err)
	}
}
