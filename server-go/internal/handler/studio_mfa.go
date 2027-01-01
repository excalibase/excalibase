package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/loginguard"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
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
	// token or address they came from. A recovery code at sign-in is not held to that
	// lock; it is held to the interim token's studioMFAMaxAttempts guesses. Routes reached signed in
	// count their own studioMFAMaxFailures per studioMFALockFor, apart from that lock.
	studioMFAMaxAttempts = 5
	studioMFAMaxFailures = 5
	studioMFALockFor     = 15 * time.Minute
	studioMFARecoveryN   = 10
	studioMFACookie      = "excali_mfa"
	// studioMFAInviteCookie holds an invite a provider sign-in carried, until the second step is done.
	studioMFAInviteCookie = "excali_mfa_invite"
	studioMFABodyLimit    = 4096

	auditActionStudioMFAEnable  = "studio_mfa.enable"
	auditActionStudioMFADisable = "studio_mfa.disable"
	auditActionStudioMFAReset   = "studio_mfa.admin_reset"
	auditActionStudioMFALocked  = "studio_mfa.locked"
	// auditActionStudioMFARegenerate is a fresh set of recovery codes replacing the old ones (EXC-990).
	auditActionStudioMFARegenerate = "studio_mfa.recovery_regenerate"

	msgMFAInvalidCode   = "invalid code"
	msgMFAInvalidSignIn = "invalid or expired sign-in"
	msgMFAUnavailable   = "two-step sign-in is unavailable; use a recovery code"
)

var (
	errMFACode        = errors.New("code is wrong")
	errMFALocked      = errors.New("second step is locked")
	errMFANotEnrolled = errors.New("two-step sign-in is off")
	errMFAVault       = errors.New("secret is unavailable")
	errMFAPassword    = errors.New("password is wrong")
	// errMFAUnavailable is a password check refused because its attempt could not be counted.
	errMFAUnavailable = errors.New("attempt counter is unavailable")
)

// studioMFAVault is the sealed store the TOTP secrets live in, like the
// platform's other secrets.
type studioMFAVault interface {
	Get(path string) (map[string]string, error)
	Put(path string, data map[string]string) error
	Delete(path string) error
}

// afterSecondStep does what a provider sign-in held back until the code was right (the sign-up credit,
// an invite) and answers what happened, for Studio to act on.
type afterSecondStep func(w http.ResponseWriter, r *http.Request, user *domain.User) map[string]string

type StudioMFAHandler struct {
	store storage.StudioMFAStore
	vault studioMFAVault
	auth  *AuthHandler
	now   func() time.Time
	after afterSecondStep
	// passwordless reads the no-password mark for Reauthenticate; nil reads every account as having a password.
	passwordless passwordlessReader
}

// SetAfterSignIn wires the work a provider sign-in defers until the second step is done.
func (h *StudioMFAHandler) SetAfterSignIn(after afterSecondStep) { h.after = after }

func NewStudioMFAHandler(store storage.StudioMFAStore, vault studioMFAVault, authHandler *AuthHandler) *StudioMFAHandler {
	return &StudioMFAHandler{store: store, vault: vault, auth: authHandler, now: time.Now}
}

func studioMFAVaultPath(userID string) string { return "studio-mfa/" + userID }

// codeBody is what the second step, confirm and disable take: one TOTP code or one recovery code.
type codeBody struct {
	Password     string `json:"password"`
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
	ctx, now, tokenHash := r.Context(), h.now(), auth.HashToken(token)
	user, ok := h.challengedUser(ctx, w, tokenHash, now)
	if !ok {
		return
	}
	userID := user.ID
	// Read before anything is counted: a vault that cannot answer is no wrong guess.
	secret, err := h.secretFor(userID, body)
	if err != nil {
		h.refuse(w, err)
		return
	}
	// Each guess is counted on the token and on the account before its code is looked at.
	if _, err := awaited(ctx, func(ctx context.Context) (string, error) {
		return h.store.ReserveStudioMFAChallengeAttempt(ctx, tokenHash, now, studioMFAMaxAttempts)
	}); err != nil {
		refuseSignInStep(w, err)
		return
	}
	if err := h.checkSignInFactor(ctx, r, userID, body, secret, now); err != nil {
		h.refuse(w, err)
		return
	}
	// Spent only once the code is right, and by one request only.
	if _, err := awaited(ctx, func(ctx context.Context) (string, error) {
		return h.store.ConsumeStudioMFAChallenge(ctx, tokenHash, now)
	}); err != nil {
		refuseSignInStep(w, err)
		return
	}
	raw, expiry, err := h.auth.startSession(r, w, user, sessionMethodTwoStep)
	if err != nil {
		writeSignInFailure(w, err, msgTokenCreationFailed)
		return
	}
	http.SetCookie(w, auth.NewCookie(studioMFACookie, "", -1, http.SameSiteStrictMode))
	h.auth.recordLogin(r, user)
	response := sessionBody(r, raw, expiry, user)
	if h.after != nil {
		if outcome := h.after(w, r, user); len(outcome) > 0 {
			response["outcome"] = outcome
		}
	}
	writeJSON(w, response)
}

// challengedUser is the account whose sign-in waits on this interim token.
func (h *StudioMFAHandler) challengedUser(ctx context.Context, w http.ResponseWriter, tokenHash string, now time.Time) (*domain.User, bool) {
	userID, err := awaited(ctx, func(ctx context.Context) (string, error) {
		return h.store.StudioMFAChallengeUser(ctx, tokenHash, now)
	})
	if err != nil {
		refuseSignInStep(w, err)
		return nil, false
	}
	// Read before the challenge is spent: an undo of a change of address after
	// this read ends the challenge or refuses the session made afterwards.
	user, err := awaited(ctx, func(ctx context.Context) (*domain.User, error) {
		return h.auth.userStore.FindUserByID(ctx, userID)
	})
	if err != nil || user == nil || !user.Active || user.EmailVerifiedAt == nil {
		refuseSignInStep(w, err)
		return nil, false
	}
	return user, true
}

func refuseSignInStep(w http.ResponseWriter, err error) {
	writeReadRefusal(w, err, http.StatusUnauthorized, msgMFAInvalidSignIn,
		storage.ErrStudioMFAChallengeInvalid, storage.ErrUserNotFound)
}

// secretFor reads the sealed secret when a TOTP code is to be checked; a recovery code needs none, so
// it works while the vault is sealed.
func (h *StudioMFAHandler) secretFor(userID string, body codeBody) (string, error) {
	if body.RecoveryCode != "" {
		return "", nil
	}
	return h.readSecret(userID)
}

func (h *StudioMFAHandler) readSecret(userID string) (string, error) {
	sealed, err := h.vault.Get(studioMFAVaultPath(userID))
	if err != nil || sealed["secret"] == "" {
		log.Printf("ERROR: studio mfa secret for %s unreadable: %v", userID, err)
		return "", errMFAVault
	}
	return sealed["secret"], nil
}

// reserveAttempt counts one guess against the account before its code is looked at, so parallel guesses
// cannot all slip past a lock that only the first failure would have set. A locked factor is refused.
func (h *StudioMFAHandler) reserveAttempt(ctx context.Context, userID string, now time.Time) (*domain.StudioMFA, error) {
	factor, err := h.store.ReserveStudioMFAAttempt(ctx, userID, now, studioMFAMaxFailures, studioMFALockFor)
	if errors.Is(err, storage.ErrStudioMFALocked) {
		return nil, errMFALocked
	}
	return factor, err
}

// checkSecondFactor is the sign-in lock's check: only checkSignInFactor calls it; routes reached signed
// in use checkSessionFactor.
func (h *StudioMFAHandler) checkSecondFactor(ctx context.Context, r *http.Request, userID string, body codeBody, secret string, now time.Time) error {
	factor, err := h.reserveAttempt(ctx, userID, now)
	if err != nil {
		return err
	}
	if !factor.Enrolled() {
		return errMFANotEnrolled
	}
	matched, err := h.matchCode(ctx, factor, body, secret, now)
	if err != nil {
		return err
	}
	if !matched {
		h.auditLock(r, factor, now)
		return errMFACode
	}
	return h.store.ClearStudioMFAFailures(ctx, userID)
}

// checkSignInFactor is the second step of a sign-in. A recovery code there is held to the interim
// token's count (ReserveStudioMFAChallengeAttempt in CompleteLogin), not to the account's lock: wrong
// app codes from whoever has the password must not keep the account holder out. Its slow hash waits
// its turn in the password line, and runs before the lock is read, so a lock set meanwhile is seen and
// kept. Routes reached signed in use checkSessionFactor.
func (h *StudioMFAHandler) checkSignInFactor(ctx context.Context, r *http.Request, userID string, body codeBody, secret string, now time.Time) error {
	if body.RecoveryCode == "" {
		return h.checkSecondFactor(ctx, r, userID, body, secret, now)
	}
	var hash string
	if err := auth.RunHashInPasswordGate(ctx, loginAddress(clientIP(r)), func() {
		hash = hashRecovery(userID, body.RecoveryCode)
	}); err != nil {
		return err
	}
	factor, err := h.store.StudioMFA(ctx, userID)
	if err != nil {
		return err
	}
	if !factor.Enrolled() {
		return errMFANotEnrolled
	}
	matched, err := h.store.UseStudioRecoveryCode(ctx, userID, hash, now)
	if err != nil {
		return err
	}
	if !matched {
		return errMFACode
	}
	if factor.LockedAt(now) {
		return nil // the lock on app codes stays: a recovery code buys no extra app-code guesses
	}
	return h.store.ClearStudioMFAFailures(ctx, userID)
}

// checkSessionFactor proves an app code or an unused recovery code on a route only a signed-in session
// reaches. Those routes keep a count of their own: wrong codes at sign-in, from whoever has the password,
// must not keep the signed-in holder from changing the password or the codes. Each guess is counted
// before its code is looked at, and a guess that cannot be counted is refused.
func (h *StudioMFAHandler) checkSessionFactor(ctx context.Context, r *http.Request, userID string, body codeBody, secret string, now time.Time) error {
	factor, err := h.store.StudioMFA(ctx, userID)
	if err != nil {
		return err
	}
	if !factor.Enrolled() {
		return errMFANotEnrolled
	}
	res, err := h.takeSessionGuess(ctx, userID)
	if err != nil {
		return err
	}
	matched, err := h.matchCode(ctx, factor, body, secret, now)
	if err != nil {
		return err
	}
	if !matched {
		h.auditSessionLock(r, userID, res)
		return errMFACode
	}
	h.clearSessionGuesses(ctx, userID)
	return nil
}

// takeSessionGuess counts one code guess on a route reached signed in.
func (h *StudioMFAHandler) takeSessionGuess(ctx context.Context, userID string) (ratelimit.Result, error) {
	res, err := h.sessionGuesses().Attempt(ctx, studioMFASessionKey(userID))
	if err != nil {
		return res, fmt.Errorf(errWithCauseFormat, errMFAUnavailable, err)
	}
	if !res.Allowed {
		return res, errMFALocked
	}
	return res, nil
}

// clearSessionGuesses forgets the wrong guesses after a right code. A count that cannot be cleared only
// runs out with its window, so the change the right code allowed still goes ahead.
func (h *StudioMFAHandler) clearSessionGuesses(ctx context.Context, userID string) {
	if err := h.sessionGuesses().Succeeded(ctx, studioMFASessionKey(userID)); err != nil {
		log.Printf("ERROR: clear two-step guesses: %v", err)
	}
}

// sessionGuesses is the account pages' count, kept apart from the sign-in lock in the same shared
// counter as the sign-in budgets, so every replica sees it.
func (h *StudioMFAHandler) sessionGuesses() *loginguard.Guard {
	return loginguard.New(h.auth.rateCounter, studioMFAMaxFailures, studioMFALockFor)
}

func studioMFASessionKey(userID string) string { return "studio-mfa-session|" + userID }

func (h *StudioMFAHandler) auditSessionLock(r *http.Request, userID string, res ratelimit.Result) {
	if res.Hits >= studioMFAMaxFailures {
		h.auditEntry(r, userID, auditActionStudioMFALocked, userID)
	}
}

func (h *StudioMFAHandler) auditLock(r *http.Request, factor *domain.StudioMFA, now time.Time) {
	if factor.LockedAt(now) {
		h.auditEntry(r, factor.UserID, auditActionStudioMFALocked, factor.UserID)
	}
}

func (h *StudioMFAHandler) matchCode(ctx context.Context, factor *domain.StudioMFA, body codeBody, secret string, now time.Time) (bool, error) {
	if body.RecoveryCode != "" {
		return h.store.UseStudioRecoveryCode(ctx, factor.UserID, hashRecovery(factor.UserID, body.RecoveryCode), now)
	}
	step, ok := totp.Verify(secret, body.Code, now, factor.LastStep)
	if !ok {
		return false, nil
	}
	return h.store.UseStudioMFAStep(ctx, factor.UserID, step)
}

// revokeTokens ends every session and access token of the account except keepHash. A second step that
// older credentials could skip would protect nothing.
func (h *StudioMFAHandler) revokeTokens(ctx context.Context, userID, keepHash string) error {
	_, err := auth.EndCredentials(ctx, h.auth.tokenStore, userID, auth.CredentialSweep{Keep: keepHash, AccessKeys: true})
	return err
}

// refuse answers a failed second factor. The wrong-code answer never says
// whether a lock is near; only a locked factor says to wait.
func (h *StudioMFAHandler) refuse(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errMFACode), errors.Is(err, errMFANotEnrolled):
		httpError(w, msgMFAInvalidCode, http.StatusUnauthorized)
	case errors.Is(err, errPasswordLocked):
		writeTooManySignIns(w)
	case errors.Is(err, errMFALocked):
		w.Header().Set(headerRetryAfter, strconv.Itoa(int(studioMFALockFor.Seconds())))
		httpError(w, "too many failed attempts; try again later", http.StatusTooManyRequests)
	case errors.Is(err, errMFAVault):
		httpError(w, msgMFAUnavailable, http.StatusServiceUnavailable)
	case errors.Is(err, errMFAPassword):
		httpError(w, "incorrect password", http.StatusForbidden)
	case errors.Is(err, errMFAUnavailable):
		log.Printf("ERROR: studio mfa: %v", err)
		w.Header().Set(headerRetryAfter, strconv.Itoa(passwordBusyRetrySeconds))
		httpError(w, "sign-in is unavailable; try again shortly", http.StatusServiceUnavailable)
	case errors.Is(err, auth.ErrBusy):
		writePasswordBusy(w, err)
	default:
		log.Printf("ERROR: studio mfa: %v", err)
		httpError(w, msgInternalError, http.StatusInternalServerError)
	}
}

// refuseInSession answers a failed step on a route the person reaches already
// signed in. A wrong code is a 400 there: Studio treats every 401 as an ended
// session and signs the person out.
func (h *StudioMFAHandler) refuseInSession(w http.ResponseWriter, err error) {
	if errors.Is(err, errMFACode) || errors.Is(err, errMFANotEnrolled) {
		httpError(w, msgMFAInvalidCode, http.StatusBadRequest)
		return
	}
	h.refuse(w, err)
}

// Status serves GET /api/auth/mfa: whether the signed-in account has the second step on, and how many
// recovery codes it has left when it does.
func (h *StudioMFAHandler) Status(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	factor, err := h.store.StudioMFA(r.Context(), user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if !factor.Enrolled() {
		writeJSON(w, twoStepStatus{})
		return
	}
	left, err := h.store.StudioRecoveryCodesLeft(r.Context(), user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	writeJSON(w, twoStepStatus{Enabled: true, RecoveryCodesLeft: &left})
}

// Enroll serves POST /api/auth/mfa/enroll: a fresh secret, sealed in the vault, for the QR code.
func (h *StudioMFAHandler) Enroll(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeCodeBody(w, r)
	if !ok {
		return
	}
	user := auth.GetUser(r.Context())
	if err := h.auth.recheckPassword(r, user, body.Password); err != nil {
		h.refuse(w, err)
		return
	}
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
	if err := h.auth.recheckPassword(r, user, body.Password); err != nil {
		h.refuse(w, err)
		return
	}
	secret, err := h.readSecret(user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	step, err := h.confirmingStep(ctx, r, factor, secret, body.Code, now)
	if err != nil {
		h.refuseInSession(w, err)
		return
	}
	codes, err := totp.NewRecoveryCodes(studioMFARecoveryN)
	if err != nil {
		h.refuse(w, err)
		return
	}
	hashes := hashRecoveryCodes(user.ID, codes)
	// Old credentials go first: if they cannot be ended the second step stays off.
	if err := h.revokeTokens(ctx, user.ID, currentTokenHash(r)); err != nil {
		h.refuse(w, err)
		return
	}
	if err := h.store.ConfirmStudioMFA(ctx, user.ID, step, hashes, now); err != nil {
		h.refuse(w, err)
		return
	}
	// A token minted between the sweep and the switch dies too.
	if err := h.revokeTokens(ctx, user.ID, currentTokenHash(r)); err != nil {
		log.Printf("ERROR: second sweep of credentials for %s: %v", user.ID, err)
	}
	h.auditEntry(r, user.ID, auditActionStudioMFAEnable, user.ID)
	writeJSON(w, map[string]any{"enabled": true, "recoveryCodes": codes})
}

func currentTokenHash(r *http.Request) string {
	if token := auth.GetToken(r.Context()); token != nil {
		return token.TokenHash
	}
	return ""
}

// confirmingStep counts the guess, then checks the first code against the secret just sealed.
func (h *StudioMFAHandler) confirmingStep(ctx context.Context, r *http.Request, factor *domain.StudioMFA, secret, code string, now time.Time) (int64, error) {
	res, err := h.takeSessionGuess(ctx, factor.UserID)
	if err != nil {
		return 0, err
	}
	step, ok := totp.Verify(secret, code, now, 0)
	if !ok {
		h.auditSessionLock(r, factor.UserID, res)
		return 0, errMFACode
	}
	h.clearSessionGuesses(ctx, factor.UserID)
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
	factor, err := h.store.StudioMFA(r.Context(), user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if !factor.Enrolled() {
		httpError(w, msgMFANotOn, http.StatusConflict)
		return
	}
	secret, err := h.secretFor(user.ID, body)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if err := h.checkSessionFactor(r.Context(), r, user.ID, body, secret, h.now()); err != nil {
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
	// The account's old sessions and access tokens go with its second step: whoever held them is
	// exactly who the reset is for.
	if err := h.revokeTokens(r.Context(), targetID, ""); err != nil {
		h.refuse(w, err)
		return
	}
	if err := h.Forget(r.Context(), targetID); err != nil {
		h.refuse(w, err)
		return
	}
	h.auditEntry(r, admin.ID, auditActionStudioMFAReset, targetID)
	writeJSON(w, map[string]string{"status": "reset", "userId": targetID})
}

// ForgetSecret drops the sealed secret of a second step whose factor is already gone.
func (h *StudioMFAHandler) ForgetSecret(userID string) error {
	return h.vault.Delete(studioMFAVaultPath(userID))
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
