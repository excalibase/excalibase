package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/abuse"
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/loginguard"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

// msgInternalError is the only detail a caller gets for an unexpected failure.
const msgInternalError = "internal error"

const errNotAuthenticated = "not authenticated"

type AuthHandler struct {
	// creditSignup tells the credit ledger about sign-ups and verified addresses (EXC-866); nil when not wired.
	creditSignup   CreditSignup
	userStore      storage.UserStore
	tokenStore     storage.TokenStore
	accessKeyFlags features.Flags            // gates minting access keys; nil keeps every new token a legacy one
	keyPolicies    storage.KeyPolicyResolver // finds a key policy's org; nil refuses every key policy
	orgStore       storage.OrgStore          // optional — joins an org through an invite token at registration
	instanceStore  storage.InstanceStore     // optional — lets CreateToken bind a PAT to a project the caller can see
	orgGuard       *orgguard.Guard
	auditLog       auditWriter        // optional — records PAT rotations
	signupGuard    *abuse.SignupGuard // optional — EXC-755
	inviteOnly     bool               // when true, only an invite token (or the first admin) may register
	setupTokens    storage.SetupTokenStore
	// ceilings bound what a service token may mint or rotate for each
	// principal it manages (EXC-485); a principal without one gets nothing.
	ceilings   map[string][]string
	verifier   *EmailVerifier
	loginGuard *loginguard.Guard
	// rateCounter holds the sign-in counts; production shares it between replicas.
	rateCounter ratelimit.Counter
	failureCap  int
	// accountSlowdown makes guessing at one account across many addresses cost
	// time; it never refuses, so it cannot lock the owner out.
	accountSlowdown *loginguard.Slowdown
	// sleep waits out a delay; tests replace it.
	sleep func(context.Context, time.Duration) error
	// personalOrgs gives every account its personal org when it signs in
	// (EXC-553); nil in self-hosted mode, which keeps its one default org.
	personalOrgs auth.PersonalOrgStore
	// studioMFA is the second sign-in step (EXC-14); nil until wired.
	studioMFA studioSecondStep
	// background runs the work a sign-up does off its request, so a taken and a
	// new account cost the same: the default is a goroutine.
	background func(func())
}

// studioSecondStep is what sign-in asks of the two-step handler: whether an
// account must answer a code, and to forget an account's factor when it is deleted.
type studioSecondStep interface {
	Challenge(ctx context.Context, w http.ResponseWriter, userID string) (token string, required bool, err error)
	Forget(ctx context.Context, userID string) error
}

// SetStudioMFA makes every sign-in path ask accounts with the second step on for their code.
func (h *AuthHandler) SetStudioMFA(step studioSecondStep) { h.studioMFA = step }

// SetPersonalOrgs makes every sign-in ensure the account's personal org.
func (h *AuthHandler) SetPersonalOrgs(s auth.PersonalOrgStore) { h.personalOrgs = s }

// Five guesses per account and address per quarter hour (IPv6 per /64):
// whoever is guessing locks only their own address, never the owner signing in
// from another. Past 20 wrong guesses at one account from anywhere, each further
// one adds a wait before the password is checked, up to five seconds.
const (
	defaultLoginAttempts = 5
	accountFreeFailures  = 20
	// DefaultAccountFailureCap is how many failed sign-ins one account takes in a
	// window, from all addresses together, before it refuses every attempt: ten
	// times the old cap, so locking an owner out takes hundreds of addresses.
	DefaultAccountFailureCap = 1000
	accountDelayStep         = 250 * time.Millisecond
	accountDelayCap          = 5 * time.Second
	defaultLoginWindow       = 15 * time.Minute
)

// maxLoginNameBytes is the longest username or e-mail address a sign-in may name: an address
// is at most 254 bytes, so anything longer matches no account and is not worth counting.
const maxLoginNameBytes = 320

// SetRateCounter makes the sign-in budgets count in counter, which every replica must share.
func (h *AuthHandler) SetRateCounter(counter ratelimit.Counter) {
	h.rateCounter = counter
	h.loginGuard = loginguard.New(counter, defaultLoginAttempts, defaultLoginWindow)
	h.accountSlowdown = newAccountSlowdown(counter, h.failureCap)
}

// SetLoginGuard replaces the per-account-and-address sign-in budget.
func (h *AuthHandler) SetLoginGuard(g *loginguard.Guard) { h.loginGuard = g }

// SetEmailVerifier wires the verification mail every Studio account must
// answer before it can sign in. Without it no account but the first admin
// can be created.
func (h *AuthHandler) SetEmailVerifier(v *EmailVerifier) { h.verifier = v }

// SetSetupTokenStore wires the one-time first-admin setup token check
// (EXC-451). Required for Register to ever create a platform_admin — with it
// unset, Register always takes the ordinary "user" path and a fresh platform
// can never bootstrap, which fails loudly (missing store, not a fallback)
// rather than silently minting an unguarded admin.
func (h *AuthHandler) SetSetupTokenStore(s storage.SetupTokenStore) { h.setupTokens = s }

// SetInstanceStore wires the instance store CreateToken uses to confirm the
// caller may see the project a new PAT is bound to.
// SetOrgGuard makes an invite into a suspended owner's org refuse at sign-up (EXC-845).
func (h *AuthHandler) SetOrgGuard(guard *orgguard.Guard) { h.orgGuard = guard }

func (h *AuthHandler) SetInstanceStore(s storage.InstanceStore) { h.instanceStore = s }

// NewAuthHandler counts sign-ins in process until SetRateCounter hands it the shared counter;
// main always does, tests that do not care leave it.
func NewAuthHandler(userStore storage.UserStore, tokenStore storage.TokenStore) *AuthHandler {
	h := &AuthHandler{
		userStore:  userStore,
		tokenStore: tokenStore,
		sleep:      sleepContext,
		background: func(task func()) { go task() },
	}
	h.SetAccountFailureCap(DefaultAccountFailureCap)
	h.SetRateCounter(ratelimit.NewMemory())
	return h
}

// SetAuditLog enables audit entries for token rotation. Nil (the default)
// keeps rotation working without an audit sink.
func (h *AuthHandler) SetAuditLog(auditLog auditWriter) { h.auditLog = auditLog }

// SetInviteOnly closes open self-registration: once the platform has its first
// admin, only a registration carrying a live org invite token may proceed. Default (false)
// keeps registration open for back-compat / self-hosted single-tenant use.
func (h *AuthHandler) SetInviteOnly(v bool) { h.inviteOnly = v }

// SetSignupGuard refuses throwaway mail and floods of sign-ups from one network (EXC-755); nil allows all.
func (h *AuthHandler) SetSignupGuard(guard *abuse.SignupGuard) { h.signupGuard = guard }

func (h *AuthHandler) SetOrgStore(orgStore storage.OrgStore) {
	h.orgStore = orgStore
}

// registerRequest is the POST /api/auth/register body. SetupToken is only
// consulted on the very first registration (EXC-451): it mints the
// platform_admin and is ignored on every registration after that.
// InviteToken is consulted on every OTHER registration (EXC-468): it spends
// a one-time org-invite link and is ignored on the first registration's own
// admin promotion (though a first admin may also arrive via an invite link,
// e.g. to join an org another install already created).
type registerRequest struct {
	Username    string `json:"username"`
	Email       string `json:"email"`
	Password    string `json:"password"`
	SetupToken  string `json:"setupToken"`
	InviteToken string `json:"inviteToken"`
	// CreditTermsVersion is the credit terms the person ticked at sign-up; empty when they did not.
	CreditTermsVersion string `json:"creditTermsVersion"`
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}
	if status, msg := h.checkRegistration(r.Context(), req.Username, req.Email, req.Password); status != 0 {
		httpError(w, msg, status)
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writePasswordBusy(w, err)
		return
	}

	// First-run detection only picks the branch below; the atomic token burn
	// in CreateFirstAdmin decides who actually becomes admin (EXC-451).
	allUsers, err := h.userStore.FindAllUsers(r.Context())
	if err != nil {
		httpError(w, msgInternalError, http.StatusInternalServerError)
		return
	}
	isFirstUser := len(domain.HumanUsers(allUsers)) == 0

	if !isFirstUser {
		if err := h.signupGuard.CheckEmail(r.Context(), req.Email); err != nil {
			writeSignupRefusal(w, err)
			return
		}
	}

	inviteHash, status, msg := h.checkRegistrationInvite(r.Context(), req.InviteToken, req.Email, isFirstUser)
	if status != 0 {
		httpError(w, msg, status)
		return
	}
	// The network's budget is spent only by a sign-up nothing has refused, and
	// never by a live invite, which names the address it is for.
	if !isFirstUser && inviteHash == "" {
		if err := h.spendSignup(r); err != nil {
			writeSignupRefusal(w, err)
			return
		}
	}
	if !isFirstUser && !h.verifier.Available() {
		httpError(w, "sign-up is unavailable: verification email cannot be sent", http.StatusServiceUnavailable)
		return
	}

	if usernameTaken, emailTaken := h.registrationTaken(r.Context(), req.Username, req.Email); usernameTaken || emailTaken {
		if isFirstUser {
			httpError(w, "username or email already in use", http.StatusConflict)
			return
		}
		// The same answer and the same work as a new sign-up, so the form cannot
		// be used to learn which usernames and addresses already have an account:
		// the outcome goes to the address by mail, off the request path.
		h.background(func() { h.mailAccountExists(req.Email, emailTaken) })
		writeRegistrationPending(w, req.Email)
		return
	}

	now := time.Now()
	user := &domain.User{
		ID:           auth.GenerateID(),
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: hash,
		Role:         "user",
		Active:       true,
		Kind:         domain.UserKindHuman,
		CreatedAt:    &now,
	}
	if isFirstUser {
		h.registerFirstAdmin(w, r, req.SetupToken, inviteHash, user, now)
		return
	}
	h.registerMember(w, r, inviteHash, user, req.CreditTermsVersion)
}

// registerFirstAdmin creates the platform's first admin. The one-time setup
// token proves who is installing the platform, so the account is created
// verified and signed in.
func (h *AuthHandler) registerFirstAdmin(w http.ResponseWriter, r *http.Request, setupToken, inviteHash string, user *domain.User, now time.Time) {
	user.EmailVerifiedAt = &now
	if !h.createFirstAdmin(w, r, setupToken, user) {
		return
	}
	if _, ok := h.joinInviteIfAny(w, r, inviteHash, user); !ok {
		return
	}
	h.issueRegistrationToken(w, r, user)
}

// registerMember creates an unverified account and mails its verification
// link. No session is issued: signing in waits for the link. An account whose
// link could not be sent is removed again, so the address stays free.
func (h *AuthHandler) registerMember(w http.ResponseWriter, r *http.Request, inviteHash string, user *domain.User, creditTerms string) {
	if !h.createSubsequentUser(w, r, user) {
		return
	}
	h.recordCreditTerms(r.Context(), user.ID, creditTerms)
	invite, ok := h.joinInviteIfAny(w, r, inviteHash, user)
	if !ok {
		return
	}
	h.background(func() { h.mailVerification(user, inviteHash, invite) })
	writeRegistrationPending(w, user.Email)
}

// writeRegistrationPending is the one answer to a sign-up that needs its address checked.
func writeRegistrationPending(w http.ResponseWriter, address string) {
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, map[string]string{"status": "verification_required", "email": address})
}

const registrationMailTimeout = 30 * time.Second

// mailVerification sends the link off the request path. An account whose link
// could not be sent is removed again, so the address stays free to try again,
// and the invite it spent goes back to pending for the invited person.
func (h *AuthHandler) mailVerification(user *domain.User, inviteHash string, spent *domain.PendingInvite) {
	ctx, cancel := context.WithTimeout(context.Background(), registrationMailTimeout)
	defer cancel()
	if err := h.verifier.Send(ctx, user); err != nil {
		log.Printf("ERROR: registration of %s: %v", user.ID, err)
		if derr := h.userStore.DeleteUser(ctx, user.ID); derr != nil {
			log.Printf("WARN: remove account %s after a failed verification mail: %v", user.ID, derr)
			return
		}
		h.restoreInvite(ctx, inviteHash, spent)
	}
}

// restoreInvite files the invite an account spent again, once the account is gone.
func (h *AuthHandler) restoreInvite(ctx context.Context, hash string, spent *domain.PendingInvite) {
	if spent == nil {
		return
	}
	restored := *spent
	restored.TokenHash = hash
	if err := h.orgStore.RestorePendingInvite(ctx, &restored); err != nil {
		log.Printf("WARN: restore the invite for %s after a failed verification mail: %v", spent.Email, err)
	}
}

// mailAccountExists tells the address's owner why no account was made.
func (h *AuthHandler) mailAccountExists(address string, emailTaken bool) {
	ctx, cancel := context.WithTimeout(context.Background(), registrationMailTimeout)
	defer cancel()
	if err := h.verifier.NotifyAccountExists(ctx, address, !emailTaken); err != nil {
		log.Printf("WARN: sign-up notice: %v", err)
	}
}

// SetBackground replaces how mail is sent off the request path; tests hold it back.
func (h *AuthHandler) SetBackground(run func(func())) { h.background = run }

// joinInviteIfAny spends the registration's invite, writing the refusal and
// returning false when it cannot be spent. The spent invite is returned so a
// rolled-back sign-up can restore it.
func (h *AuthHandler) joinInviteIfAny(w http.ResponseWriter, r *http.Request, inviteHash string, user *domain.User) (*domain.PendingInvite, bool) {
	if inviteHash == "" {
		return nil, true
	}
	invite, status, msg := h.joinInvitedOrg(r.Context(), inviteHash, user)
	if status != 0 {
		httpError(w, msg, status)
		return nil, false
	}
	return invite, true
}

// createFirstAdmin handles the very first registration: it requires the
// one-time setup token and atomically burns it while creating user as
// platform_admin (EXC-451). Returns false (response already written) on any
// failure.
func (h *AuthHandler) createFirstAdmin(w http.ResponseWriter, r *http.Request, setupToken string, user *domain.User) bool {
	if h.setupTokens == nil {
		httpError(w, "setup is not available", http.StatusInternalServerError)
		return false
	}
	// A token copied from a terminal often carries a newline.
	setupToken = strings.TrimSpace(setupToken)
	if setupToken == "" {
		httpError(w, "setup token required", http.StatusForbidden)
		return false
	}
	user.Role = "platform_admin"
	if err := h.setupTokens.CreateFirstAdmin(r.Context(), auth.HashToken(setupToken), user); err != nil {
		if errors.Is(err, storage.ErrInvalidSetupToken) {
			httpError(w, "invalid setup token", http.StatusForbidden)
			return false
		}
		httpError(w, "failed to create account", http.StatusInternalServerError)
		return false
	}

	// First-run org bootstrap. The legacy startup path used to create a
	// default org when self-hosted mode found a single user; that path runs
	// at server boot, before the wizard's first registration. So inline it
	// here: when the platform_admin lands, also create the default org and
	// add them as owner. Idempotent (skips if any org already exists).
	// Best-effort — log but don't fail the registration if it fails.
	if h.orgStore != nil {
		if err := auth.BootstrapDefaultOrg(r.Context(), h.orgStore, user.ID); err != nil {
			log.Printf("WARN: bootstrap default org failed: %v", err)
		}
	}
	return true
}

// createSubsequentUser handles every registration after the first admin. The
// setup token, if one was sent, is never consulted here — it can only ever
// mint the first admin. Whether an invite token was required at all is
// already decided by checkRegistrationInvite before this runs; by the time
// this is called, either the platform is open or a live invite was
// validated, so this only needs to write the row.
func (h *AuthHandler) createSubsequentUser(w http.ResponseWriter, r *http.Request, user *domain.User) bool {
	if err := h.userStore.CreateUser(r.Context(), user); err != nil {
		httpError(w, "failed to create account", http.StatusInternalServerError)
		return false
	}
	return true
}

// issueRegistrationToken signs the new user in with the same session token
// and cookie Login issues.
func (h *AuthHandler) issueRegistrationToken(w http.ResponseWriter, r *http.Request, user *domain.User) {
	raw, expiry, err := h.startSession(r.Context(), w, user, "registration")
	if err != nil {
		// Don't 201 with a token the user can never use again — that would
		// trap them in a loop where every subsequent request 401s.
		httpError(w, "token persistence failed", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, sessionBody(r, raw, expiry, user))
}

// ReturnSessionTokenHeader opts a caller into receiving the session secret in
// the JSON body, for a CLI or script that has no cookie jar. Browsers never
// send it: the secret stays in the httpOnly cookie, out of reach of page script.
const ReturnSessionTokenHeader = "X-Return-Session-Token"

// sessionBody is the sign-in answer. The 12-hour session secret is in it only
// when the caller asked for it (EXC-761).
func sessionBody(r *http.Request, raw string, expiry time.Time, user *domain.User) map[string]interface{} {
	body := map[string]interface{}{"expiresAt": expiry, "user": user}
	if r.Header.Get(ReturnSessionTokenHeader) == "true" {
		body["token"] = raw
	}
	return body
}

// sessionTokenTTL is how long the studio's auto-issued login PAT lives.
// Long enough to avoid daily re-login, short enough that a stolen cookie
// has bounded value. Long-lived CI tokens go through the explicit
// "Create token" UI which sets ExpiresAt=nil.
const sessionTokenTTL = 12 * time.Hour

// verifyPassword is swapped in tests to count password checks.
var verifyPassword = auth.VerifyPassword

// writePasswordBusy answers a password check the gate refused with a fast 503
// and Retry-After; any other error is an internal one.
func writePasswordBusy(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrBusy) {
		w.Header().Set(headerRetryAfter, strconv.Itoa(passwordBusyRetrySeconds))
		httpError(w, "server is busy; try again shortly", http.StatusServiceUnavailable)
		return
	}
	httpError(w, msgInternalError, http.StatusInternalServerError)
}

const (
	headerRetryAfter         = "Retry-After"
	passwordBusyRetrySeconds = 2
)

// signInAttempt is what one sign-in has counted: the per-address budget and the account's.
type signInAttempt struct {
	addressKey, guardKey string
	known                bool
	guard, slow          ratelimit.Result
}

// beginAttempt counts a sign-in against its address and its account. It answers the refusals
// itself (429 over a budget, 503 when counting fails) and says whether the sign-in may go on,
// and how long it waits before its password is checked.
func (h *AuthHandler) beginAttempt(w http.ResponseWriter, r *http.Request, guardKey string, known bool) (*signInAttempt, time.Duration, bool) {
	ctx := r.Context()
	attempt := &signInAttempt{guardKey: guardKey, known: known, addressKey: guardKey + "@" + loginAddress(clientIP(r))}
	var err error
	if attempt.guard, err = h.loginGuard.Attempt(ctx, attempt.addressKey); err != nil {
		writeAttemptsUnavailable(w, err)
		return nil, 0, false
	}
	if !attempt.guard.Allowed {
		writeTooManySignIns(w)
		return nil, 0, false
	}
	delay, slow, err := h.accountSlowdown.Begin(ctx, guardKey, known)
	if err != nil {
		h.refundAttempt(ctx, attempt)
		writeAttemptsUnavailable(w, err)
		return nil, 0, false
	}
	attempt.slow = slow
	if !slow.Allowed {
		writeTooManySignIns(w)
		return nil, 0, false
	}
	return attempt, delay, true
}

func writeTooManySignIns(w http.ResponseWriter) {
	w.Header().Set(headerRetryAfter, strconv.Itoa(int(defaultLoginWindow.Seconds())))
	httpError(w, "too many failed sign-in attempts; try again later", http.StatusTooManyRequests)
}

// refundAttempt gives back an attempt whose password was never checked, so a
// flood cannot lock an account by crowding it out.
func (h *AuthHandler) refundAttempt(ctx context.Context, attempt *signInAttempt) {
	if err := h.loginGuard.Refund(ctx, attempt.addressKey, attempt.guard); err != nil {
		log.Printf("ERROR: refund sign-in attempt: %v", err)
	}
	if err := h.accountSlowdown.Refund(ctx, attempt.guardKey, attempt.known, attempt.slow); err != nil {
		log.Printf("ERROR: refund account attempt: %v", err)
	}
}

// forgetAttempts clears the counts after a correct password. A failure only leaves the counts
// standing, which is the stricter side, so it is logged and the sign-in goes on.
func (h *AuthHandler) forgetAttempts(ctx context.Context, attempt *signInAttempt) {
	if err := h.loginGuard.Succeeded(ctx, attempt.addressKey); err != nil {
		log.Printf("ERROR: clear sign-in attempts: %v", err)
	}
	if err := h.accountSlowdown.Succeeded(ctx, attempt.guardKey); err != nil {
		log.Printf("ERROR: clear account attempts: %v", err)
	}
}

// writeAttemptsUnavailable answers a sign-in the counters could not judge. It is refused, not
// waved through: guesses must stay bounded while the count is unreadable.
func writeAttemptsUnavailable(w http.ResponseWriter, err error) {
	log.Printf("ERROR: sign-in counters unavailable, refusing: %v", err)
	w.Header().Set(headerRetryAfter, strconv.Itoa(passwordBusyRetrySeconds))
	httpError(w, "sign-in is unavailable; try again shortly", http.StatusServiceUnavailable)
}

// dummyPasswordHash is checked when no account matches, so an unknown
// identifier costs the same hash as a wrong password. A refused or failed
// hash is not remembered; the next sign-in tries again.
var dummyHashCache atomic.Pointer[string]

func dummyHash() (string, error) {
	if cached := dummyHashCache.Load(); cached != nil {
		return *cached, nil
	}
	hash, err := auth.HashPassword(auth.GenerateToken())
	if err != nil {
		return "", err
	}
	dummyHashCache.Store(&hash)
	return hash, nil
}

// Login signs in with a username or an e-mail address in the username field.
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request", http.StatusBadRequest)
		return
	}

	if len(req.Username) > maxLoginNameBytes {
		httpError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	user, err := h.findLoginUser(r.Context(), req.Username)
	if err != nil {
		log.Printf("ERROR: sign-in lookup: %v", err)
		httpError(w, "sign-in failed", http.StatusInternalServerError)
		return
	}
	// One budget per account whichever identifier names it; unknown names
	// are counted too, so the lock neither leaks which accounts exist nor
	// races concurrent guesses.
	guardKey := "name:" + req.Username
	if user != nil {
		guardKey = "user:" + user.ID
	}
	attempt, delay, ok := h.beginAttempt(w, r, guardKey, user != nil)
	if !ok {
		return
	}
	if err := h.sleep(r.Context(), delay); err != nil {
		return
	}
	// A service principal has no password and must never hold a session: its
	// only credential is a capability token minted by a platform admin. Every
	// refusal hashes once and reads the same, so the form confirms nothing.
	hash, err := dummyHash()
	if err != nil {
		h.refundAttempt(r.Context(), attempt)
		writePasswordBusy(w, err)
		return
	}
	if user != nil && !user.IsService() {
		hash = user.PasswordHash
	}
	matched, err := verifyPassword(req.Password, hash, loginAddress(clientIP(r)))
	if err != nil {
		h.refundAttempt(r.Context(), attempt)
		writePasswordBusy(w, err)
		return
	}
	if !matched || user == nil || user.IsService() {
		httpError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	h.forgetAttempts(r.Context(), attempt)
	// A suspended or revoked account holds no session: it would only meet 401s.
	// The right password has proved who is asking, so saying why is no leak.
	if !user.Active {
		httpError(w, "this account is suspended", http.StatusForbidden)
		return
	}
	if user.EmailVerifiedAt == nil {
		writeEmailNotVerified(w)
		return
	}

	if h.askSecondStep(w, r, user) {
		return
	}
	raw, expiry, err := h.startSession(r.Context(), w, user, "login")
	if err != nil {
		httpError(w, "token creation failed", http.StatusInternalServerError)
		return
	}
	h.recordLogin(r, user)

	writeJSON(w, sessionBody(r, raw, expiry, user))
}

// askSecondStep answers true once the response is written: the password was right
// but the account has the second step on, so no session is opened until the code
// arrives. A store that cannot say refuses the sign-in rather than skip the step.
func (h *AuthHandler) askSecondStep(w http.ResponseWriter, r *http.Request, user *domain.User) bool {
	if h.studioMFA == nil {
		return false
	}
	token, required, err := h.studioMFA.Challenge(r.Context(), w, user.ID)
	if err != nil {
		log.Printf("ERROR: sign-in second step for %s: %v", user.ID, err)
		httpError(w, "sign-in failed", http.StatusInternalServerError)
		return true
	}
	if required {
		writeJSON(w, map[string]any{"mfaRequired": true, "mfaToken": token, "expiresIn": int(studioMFAChallengeTTL.Seconds())})
	}
	return required
}

// LoginRecorder is the optional store capability that remembers the last sign-in.
type LoginRecorder interface {
	RecordUserLogin(ctx context.Context, userID, ip string, at time.Time) error
}

// recordLogin stores when and from where the account signed in, for the admin
// console. Best effort: a failed bookkeeping write never fails a sign-in.
func (h *AuthHandler) recordLogin(r *http.Request, user *domain.User) {
	recorder, ok := h.userStore.(LoginRecorder)
	if !ok {
		return
	}
	if err := recorder.RecordUserLogin(r.Context(), user.ID, clientIP(r), time.Now()); err != nil {
		log.Printf("WARN: record sign-in for %s: %v", user.ID, err)
	}
}

// findLoginUser resolves a sign-in identifier. One with "@" is an address,
// matched ignoring case; a username that itself holds "@" still matches when
// no address does. Both lookups always run, so the path is the same for every
// identifier of that shape.
func (h *AuthHandler) findLoginUser(ctx context.Context, identifier string) (*domain.User, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, nil
	}
	if !strings.Contains(identifier, "@") {
		return h.userStore.FindUserByUsername(ctx, identifier)
	}
	byEmail, err := h.userStore.FindUserByEmail(ctx, identifier)
	if err != nil {
		return nil, err
	}
	byName, err := h.userStore.FindUserByUsername(ctx, identifier)
	if err != nil {
		return nil, err
	}
	if byEmail != nil {
		return byEmail, nil
	}
	return byName, nil
}

// startSession issues a session-scope PAT and sets it as the session cookie.
// The 12h TTL bounds the blast radius of a leaked cookie; "session" scope
// tells it apart from long-lived CI tokens in the token list.
//
// Every sign-in path ends here, so this is where an account first becomes
// usable and gets its personal org. Without one no session is issued: the
// step is idempotent, and the next sign-in retries it.
func (h *AuthHandler) startSession(ctx context.Context, w http.ResponseWriter, user *domain.User, name string) (string, time.Time, error) {
	if h.personalOrgs != nil {
		if err := auth.EnsurePersonalOrg(ctx, h.personalOrgs, user); err != nil {
			log.Printf("ERROR: personal organization for %s: %v", user.ID, err)
			return "", time.Time{}, err
		}
	}
	raw := auth.GenerateToken()
	now := time.Now()
	expiry := now.Add(sessionTokenTTL)
	token := &domain.AccessToken{
		TokenHash:   auth.HashToken(raw),
		TokenPrefix: auth.TokenPrefix(raw),
		UserID:      user.ID,
		Name:        name,
		Scopes:      "session",
		CreatedAt:   &now,
		ExpiresAt:   &expiry,
	}
	if err := h.tokenStore.CreateToken(ctx, token); err != nil {
		return "", time.Time{}, err
	}
	writeSessionCookie(w, raw, expiry)
	return raw, expiry, nil
}

// writeEmailNotVerified refuses a sign-in whose password was right but whose
// address was never proven; the code lets Studio offer a new link.
func writeEmailNotVerified(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": "email not verified", "code": "email_not_verified", "status": http.StatusForbidden,
	})
}

// Logout revokes the caller's current PAT and clears the session cookie.
// Returns 200 even if no token is present so client logout is idempotent. If
// the token cannot be deleted it is still alive, so the answer is a 500 (the
// cookie is cleared either way).
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	var revokeErr error
	if t := auth.GetToken(r.Context()); t != nil {
		revokeErr = h.tokenStore.DeleteToken(r.Context(), t.TokenHash)
	}
	clearSessionCookie(w)
	if revokeErr != nil {
		log.Printf("ERROR: logout could not revoke the session token: %v", revokeErr)
		httpError(w, msgInternalError, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

// writeSessionCookie sets the session PAT as an httpOnly __Host- cookie. The
// cookie is the studio's auth path; XSS in the React app cannot read it. The
// unprefixed cookie an earlier release set is cleared alongside.
func writeSessionCookie(w http.ResponseWriter, raw string, expiry time.Time) {
	cookie := auth.NewCookie(auth.LegacySessionCookieName, raw, 0, http.SameSiteStrictMode)
	cookie.Expires = expiry
	http.SetCookie(w, cookie)
	auth.ClearLegacyCookie(w, auth.LegacySessionCookieName)
}

// clearSessionCookie tells the browser to drop the cookie immediately.
func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, auth.NewCookie(auth.LegacySessionCookieName, "", -1, http.SameSiteStrictMode))
	auth.ClearLegacyCookie(w, auth.LegacySessionCookieName)
}

func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, errNotAuthenticated, http.StatusUnauthorized)
		return
	}
	writeJSON(w, user)
}

func (h *AuthHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := h.userStore.FindAllUsers(r.Context())
	if err != nil {
		httpError(w, "failed to list users", http.StatusInternalServerError)
		return
	}
	writeJSON(w, users)
}

func (h *AuthHandler) CreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Email    string `json:"email"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Username == "" || req.Email == "" || req.Password == "" {
		httpError(w, "username, email, and password are required", http.StatusBadRequest)
		return
	}
	if !isValidUsername(req.Username) {
		httpError(w, usernameRule, http.StatusBadRequest)
		return
	}
	if !auth.IsValidPlatformRole(req.Role) {
		httpError(w, "invalid role", http.StatusBadRequest)
		return
	}
	// An admin-made account meets the same rules a sign-up does.
	if !isValidEmail(req.Email) {
		httpError(w, "invalid email format", http.StatusBadRequest)
		return
	}
	if err := h.signupGuard.CheckEmail(r.Context(), req.Email); err != nil {
		writeSignupRefusal(w, err)
		return
	}
	if msg := isValidPassword(req.Password); msg != "" {
		httpError(w, msg, http.StatusBadRequest)
		return
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writePasswordBusy(w, err)
		return
	}

	now := time.Now()
	user := &domain.User{
		ID:           auth.GenerateID(),
		Username:     req.Username,
		Email:        req.Email,
		PasswordHash: hash,
		Role:         req.Role,
		Active:       true,
		Kind:         domain.UserKindHuman,
		CreatedAt:    &now,
	}

	if err := h.userStore.CreateUser(r.Context(), user); err != nil {
		httpError(w, safeError(err), http.StatusBadRequest)
		return
	}
	// The account verifies like every other; without mail an admin marks it.
	if h.verifier.Available() {
		if err := h.verifier.Send(r.Context(), user); err != nil {
			log.Printf("WARN: verification mail for %s: %v", user.ID, err)
		}
	}

	w.WriteHeader(http.StatusCreated)
	writeJSON(w, user)
}

// checkRegistration validates the submitted fields. It says nothing about
// whether the name or address is in use: that is registrationTaken's question,
// asked only once the caller is allowed to register at all.
func (h *AuthHandler) checkRegistration(ctx context.Context, username, email, password string) (int, string) {
	if username == "" || email == "" || password == "" {
		return http.StatusBadRequest, "username, email, and password are required"
	}
	if !isValidUsername(username) {
		return http.StatusBadRequest, usernameRule
	}
	if !isValidEmail(email) {
		return http.StatusBadRequest, "invalid email format"
	}
	if msg := isValidPassword(password); msg != "" {
		return http.StatusBadRequest, msg
	}
	return 0, ""
}

// registrationTaken reports whether the username and the address already have an
// account; both lookups always run. A service principal occupies its name too:
// registration can never take over a service identity.
func (h *AuthHandler) registrationTaken(ctx context.Context, username, email string) (usernameTaken, emailTaken bool) {
	byName, _ := h.userStore.FindUserByUsername(ctx, username)
	byEmail, _ := h.userStore.FindUserByEmail(ctx, email)
	return byName != nil, byEmail != nil
}

// checkRegistrationInvite validates an invite token before any account is
// created. Without one, only the first registration or open mode may proceed:
// an email that matches a pending invite grants nothing on its own.
func (h *AuthHandler) checkRegistrationInvite(ctx context.Context, token, address string, firstUser bool) (string, int, string) {
	if token == "" {
		if h.inviteOnly && !firstUser {
			return "", http.StatusForbidden, "registration is invite-only"
		}
		return "", 0, ""
	}
	if h.orgStore == nil {
		return "", http.StatusBadRequest, storage.ErrInviteInvalid.Error()
	}
	hash := hashToken(token)
	invite, err := h.orgStore.FindPendingInviteByToken(ctx, hash, time.Now())
	if err != nil {
		return "", inviteErrorStatus(err), inviteErrorMessage(err)
	}
	if !strings.EqualFold(invite.Email, address) {
		return "", http.StatusForbidden, errInviteForAnotherAddress
	}
	if err := h.orgGuard.CheckOrg(ctx, invite.OrgID); err != nil {
		return "", http.StatusForbidden, orgguard.Message
	}
	return hash, 0, ""
}

// joinInvitedOrg spends the invite for the account just created. If the token
// was spent in between, the account is removed again so a refused invite
// leaves nothing behind.
func (h *AuthHandler) joinInvitedOrg(ctx context.Context, hash string, user *domain.User) (*domain.PendingInvite, int, string) {
	invite, err := h.orgStore.AcceptPendingInvite(ctx, hash, user.ID, time.Now())
	if err == nil {
		return invite, 0, ""
	}
	if derr := h.userStore.DeleteUser(ctx, user.ID); derr != nil {
		log.Printf("WARN: remove account %s after a refused invite: %v", user.ID, derr)
	}
	return nil, inviteErrorStatus(err), inviteErrorMessage(err)
}

const (
	auditActionMarkEmailVerified = "user.email.mark_verified"
	auditResourceUser            = "user"
)

// MarkEmailVerified lets a platform admin vouch for an account's address, for
// an install that cannot send mail. Every use is audited.
func (h *AuthHandler) MarkEmailVerified(w http.ResponseWriter, r *http.Request) {
	userID := chi.URLParam(r, "userId")
	err := h.verifier.MarkVerified(r.Context(), userID)
	switch {
	case errors.Is(err, storage.ErrUserNotFound):
		httpError(w, "user not found", http.StatusNotFound)
		return
	case errors.Is(err, ErrVerificationUnavailable):
		httpError(w, err.Error(), http.StatusServiceUnavailable)
		return
	case err != nil:
		log.Printf("ERROR: mark %s verified: %v", userID, err)
		httpError(w, "failed to mark the account verified", http.StatusInternalServerError)
		return
	}
	if h.auditLog != nil {
		now := time.Now()
		var actor string
		if admin := auth.GetUser(r.Context()); admin != nil {
			actor = admin.ID
		}
		if err := h.auditLog.LogAudit(r.Context(), &domain.AuditEntry{
			UserID: actor, Action: auditActionMarkEmailVerified, Resource: auditResourceUser,
			ResourceID: userID, IPAddress: clientIP(r), Timestamp: &now,
		}); err != nil {
			log.Printf("ERROR: audit mark-verified of %s: %v", userID, err)
		}
	}
	writeJSON(w, map[string]string{"status": "verified", "userId": userID})
}

func (h *AuthHandler) DeleteUser(w http.ResponseWriter, r *http.Request) {
	userID := chi.URLParam(r, "userId")
	if err := h.userStore.DeleteUser(r.Context(), userID); err != nil {
		httpError(w, "delete failed", http.StatusInternalServerError)
		return
	}
	if h.studioMFA != nil {
		if err := h.studioMFA.Forget(r.Context(), userID); err != nil {
			log.Printf("WARN: sealed two-step secret of deleted %s not removed: %v", userID, err)
		}
	}
	writeJSON(w, map[string]string{"status": "deleted"})
}

// GetSetupStatus reports whether the platform has at least one admin user.
// Unauthenticated by design — the studio's setup wizard polls this to know
// when to render the create-admin step. Returns {hasAdmin: bool}.
func (h *AuthHandler) GetSetupStatus(w http.ResponseWriter, r *http.Request) {
	hasHuman, err := h.userStore.HasHumanUser(r.Context())
	if err != nil {
		httpError(w, "failed to read users", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]bool{"hasAdmin": hasHuman})
}

// spendSignup takes one sign-up from the client network's budget: nil to go on, else why not.
func (h *AuthHandler) spendSignup(r *http.Request) error {
	allowed, err := h.signupGuard.AllowSignup(r.Context(), clientaddr.FromRequest(r))
	if err != nil {
		log.Printf("ERROR: sign-up budget: %v", err)
		return err
	}
	if !allowed {
		return abuse.ErrSignupRateLimited
	}
	return nil
}
