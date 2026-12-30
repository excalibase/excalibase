package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/clientaddr"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/studiooauth"
)

// oauthStateCookie binds a sign-in to the browser that started it. It is
// SameSite=Lax because the provider returns the browser with a cross-site
// top-level navigation, which a Strict cookie would not survive.
const oauthStateCookie = "excali_oauth_state"

const (
	providerParam     = "provider"
	providersKey      = "providers"
	stateParam        = "state"
	codeParam         = "code"
	reasonUnavailable = "unavailable"
)

type studioSignIn interface {
	ConfiguredOn(surface studiooauth.Surface) []string
	Start(ctx context.Context, provider, inviteHash string, surface studiooauth.Surface) (string, string, error)
	Finish(ctx context.Context, provider, queryState, browserState, code string) (studiooauth.Identity, string, studiooauth.Surface, error)
}

type studioIdentities interface {
	FindUserByIdentity(ctx context.Context, provider, subject string) (*domain.User, error)
	FindUserByEmail(ctx context.Context, email string) (*domain.User, error)
	LinkStudioIdentity(ctx context.Context, provider, subject, userID, email string) error
	MarkStudioPasswordless(ctx context.Context, userID string) error
	DiscardUserPassword(ctx context.Context, userID, unusableHash string) error
}

// signInRefusal is a sign-in that ends back on Studio's login page with a
// machine-readable reason.
type signInRefusal string

func (r signInRefusal) Error() string { return string(r) }

// StudioOAuthHandler signs developers in to Studio with Google or GitHub.
type StudioOAuthHandler struct {
	signIn     studioSignIn
	auth       *AuthHandler
	identities studioIdentities
	studioURL  string
	// adminHost is the one other host a sign-in may start and finish on (EXC-987); empty when there is none.
	adminHost string
	// verifyCallback finishes a GitHub verification (EXC-899): GitHub has one
	// registered callback, so it hands such a round trip over; nil when off.
	verifyCallback http.HandlerFunc
	// linkedMail tells an account a provider sign-in was added to it; supportEmail is where to write.
	linkedMail   *StudioAccountMailer
	supportEmail string
}

// SetVerifyCallback routes the callbacks of GitHub verifications to fn.
func (h *StudioOAuthHandler) SetVerifyCallback(fn http.HandlerFunc) { h.verifyCallback = fn }

// SetLinkedSignInMail mails an existing account when a provider sign-in is added to it.
func (h *StudioOAuthHandler) SetLinkedSignInMail(mailer *StudioAccountMailer, supportEmail string) {
	h.linkedMail, h.supportEmail = mailer, supportEmail
}

// SetAdminHost lets sign-in start and finish on the admin host as well as on Studio's.
func (h *StudioOAuthHandler) SetAdminHost(host string) {
	h.adminHost = strings.ToLower(strings.TrimSpace(host))
}

// surfaceOf is the finish host a request belongs to: the admin host when it
// arrived on it, Studio otherwise. The choice only picks one of two configured
// origins; no part of the request becomes a redirect target.
func (h *StudioOAuthHandler) surfaceOf(r *http.Request) studiooauth.Surface {
	if h.adminHost != "" && requestHostname(r) == h.adminHost {
		return studiooauth.SurfaceAdmin
	}
	return studiooauth.SurfaceStudio
}

func (h *StudioOAuthHandler) originOf(surface studiooauth.Surface) string {
	if surface == studiooauth.SurfaceAdmin {
		return "https://" + h.adminHost
	}
	return h.studioURL
}

func requestHostname(r *http.Request) string {
	host := strings.ToLower(strings.TrimSpace(r.Host))
	if name, _, err := net.SplitHostPort(host); err == nil {
		return name
	}
	return host
}

func NewStudioOAuthHandler(signIn studioSignIn, authHandler *AuthHandler, identities studioIdentities, studioURL string) *StudioOAuthHandler {
	return &StudioOAuthHandler{signIn: signIn, auth: authHandler, identities: identities, studioURL: strings.TrimRight(studioURL, "/")}
}

func (h *StudioOAuthHandler) Routes(r chi.Router, limits ...func(http.Handler) http.Handler) {
	r.Get("/providers", h.Providers)
	r.With(limits...).Get("/{provider}/start", h.Start)
	r.With(limits...).Get("/{provider}/callback", h.Callback)
}

// Providers lists the sign-in providers this platform has credentials for;
// Studio shows a button for each and none when the list is empty.
func (h *StudioOAuthHandler) Providers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string][]string{providersKey: h.signIn.ConfiguredOn(h.surfaceOf(r))})
}

func (h *StudioOAuthHandler) Start(w http.ResponseWriter, r *http.Request) {
	var inviteHash string
	if invite := r.URL.Query().Get("invite"); invite != "" {
		inviteHash = hashToken(invite)
	}
	surface := h.surfaceOf(r)
	target, state, err := h.signIn.Start(r.Context(), chi.URLParam(r, providerParam), inviteHash, surface)
	if err != nil {
		log.Printf("WARN: studio sign-in start: %v", err)
		h.refuse(w, r, h.originOf(surface), startRefusal(err))
		return
	}
	http.SetCookie(w, auth.NewCookie(oauthStateCookie, state, 600, http.SameSiteLaxMode))
	rememberCreditTerms(w, r)
	http.Redirect(w, r, target, http.StatusFound)
}

// startRefusal names the reason a sign-in could not start; only the missing admin GitHub app
// gets its own, because the operator can fix it.
func startRefusal(err error) string {
	if errors.Is(err, studiooauth.ErrAdminGitHubNotConfigured) {
		return "admin_github_not_configured"
	}
	return reasonUnavailable
}

func (h *StudioOAuthHandler) Callback(w http.ResponseWriter, r *http.Request) {
	if h.verifyCallback != nil && chi.URLParam(r, providerParam) == "github" && studiooauth.IsVerifyState(r.URL.Query().Get(stateParam)) {
		h.verifyCallback(w, r)
		return
	}
	http.SetCookie(w, auth.NewCookie(oauthStateCookie, "", -1, http.SameSiteLaxMode))
	query := r.URL.Query()
	arrivedOn := h.surfaceOf(r)
	origin := h.originOf(arrivedOn)
	if query.Get("error") != "" {
		h.refuse(w, r, origin, "cancelled")
		return
	}
	creditTerms := takeCreditTerms(w, r)
	browserState, _ := auth.ReadCookie(r, oauthStateCookie)
	provider := chi.URLParam(r, providerParam)
	identity, inviteHash, surface, err := h.signIn.Finish(r.Context(), provider, query.Get(stateParam), browserState, query.Get(codeParam))
	if err != nil {
		h.refuse(w, r, origin, finishRefusal(err))
		return
	}
	// The state fixed where this sign-in may finish; a callback on any other host opens no session.
	if surface != arrivedOn {
		log.Printf("WARN: studio sign-in callback on the %s host for a %q sign-in", arrivedOn, surface)
		h.refuse(w, r, origin, finishRefusal(studiooauth.ErrStateInvalid))
		return
	}
	user, created, err := h.accountFor(withClientAddr(r.Context(), clientaddr.FromRequest(r)), identity, inviteHash)
	if err != nil {
		h.refuse(w, r, origin, accountRefusal(err))
		return
	}
	if created {
		h.auth.recordCreditTerms(r.Context(), user.ID, creditTerms)
	}
	// An account with the second step on waits for its code before anything else is done for it.
	if h.askSecondStep(w, r, origin, user, inviteHash) {
		return
	}
	if h.auth.creditSignup != nil {
		h.auth.creditSignup.GrantOnVerified(r.Context(), user.ID)
	}
	outcome := url.Values{}
	if created && inviteHash != "" {
		outcome.Set("joined", "1")
	} else if inviteHash != "" {
		h.joinExisting(r.Context(), user, inviteHash, outcome)
	}
	if _, _, err := h.auth.startSession(r, w, user, "oauth-"+provider); err != nil {
		log.Printf("ERROR: studio sign-in session for %s: %v", user.ID, err)
		h.refuse(w, r, origin, reasonFailed)
		return
	}
	h.auth.recordLogin(r, user)
	h.finish(w, r, origin, outcome)
}

// askSecondStep stops a provider sign-in at the second step for an account
// that has it on: no session is opened, the interim token (and the invite, if
// one came along) is set as a cookie, and Studio is sent on to ask for the code.
// True once the response is written.
func (h *StudioOAuthHandler) askSecondStep(w http.ResponseWriter, r *http.Request, origin string, user *domain.User, inviteHash string) bool {
	if h.auth.studioMFA == nil {
		return false
	}
	_, required, err := h.auth.studioMFA.Challenge(auth.Stamp(r.Context(), user), w, user.ID)
	if err != nil {
		log.Printf("ERROR: studio sign-in second step for %s: %v", user.ID, err)
		h.refuse(w, r, origin, reasonFailed)
		return true
	}
	if !required {
		return false
	}
	if inviteHash != "" {
		http.SetCookie(w, auth.NewCookie(studioMFAInviteCookie, inviteHash, int(studioMFAChallengeTTL.Seconds()), http.SameSiteStrictMode))
	}
	h.finish(w, r, origin, url.Values{"mfa": {"required"}})
	return true
}

// AfterSecondStep is what the provider sign-in held back: the sign-up credit, and the invite the person
// came with, now that the code has proved who they are.
func (h *StudioOAuthHandler) AfterSecondStep(w http.ResponseWriter, r *http.Request, user *domain.User) map[string]string {
	if h.auth.creditSignup != nil {
		h.auth.creditSignup.GrantOnVerified(r.Context(), user.ID)
	}
	inviteHash, ok := auth.ReadCookie(r, studioMFAInviteCookie)
	if !ok {
		return nil
	}
	http.SetCookie(w, auth.NewCookie(studioMFAInviteCookie, "", -1, http.SameSiteStrictMode))
	outcome := url.Values{}
	h.joinExisting(r.Context(), user, inviteHash, outcome)
	result := map[string]string{}
	for key := range outcome {
		result[key] = outcome.Get(key)
	}
	return result
}

func (h *StudioOAuthHandler) finish(w http.ResponseWriter, r *http.Request, origin string, outcome url.Values) {
	next := origin + "/oauth/complete"
	if len(outcome) > 0 {
		next += "?" + outcome.Encode()
	}
	http.Redirect(w, r, next, http.StatusFound)
}

// joinExisting spends an invite for an account that already existed, under
// the same rule as accepting while signed in: the invite names the account's
// verified address. A refused invite does not stop the sign-in.
func (h *StudioOAuthHandler) joinExisting(ctx context.Context, user *domain.User, inviteHash string, outcome url.Values) {
	orgs := h.auth.orgStore
	if orgs == nil {
		outcome.Set("invite_error", "invite_invalid")
		return
	}
	invite, err := orgs.FindPendingInviteByToken(ctx, inviteHash, time.Now())
	if err != nil || user.EmailVerifiedAt == nil || !strings.EqualFold(invite.Email, user.Email) ||
		h.auth.orgGuard.CheckOrg(ctx, invite.OrgID) != nil {
		outcome.Set("invite_error", "invite_invalid")
		return
	}
	if _, err := orgs.AcceptPendingInvite(ctx, inviteHash, user.ID, time.Now()); err != nil {
		outcome.Set("invite_error", inviteErrorCode(err))
		return
	}
	outcome.Set("joined", "1")
}

func inviteErrorCode(err error) string {
	switch {
	case errors.Is(err, storage.ErrAlreadyOrgMember):
		return "already_member"
	case errors.Is(err, storage.ErrOrgTakesNoNewPeople):
		return "invite_paused"
	default:
		return "invite_invalid"
	}
}

func finishRefusal(err error) string {
	switch {
	case errors.Is(err, studiooauth.ErrStateInvalid):
		return "state"
	case errors.Is(err, studiooauth.ErrEmailNotVerified):
		return "email_not_verified"
	default:
		log.Printf("WARN: studio sign-in: %v", err)
		return "failed"
	}
}

func accountRefusal(err error) string {
	var refusal signInRefusal
	if errors.As(err, &refusal) {
		return string(refusal)
	}
	if errors.Is(err, auth.ErrBusy) {
		return refusalBusy
	}
	log.Printf("ERROR: studio sign-in account: %v", err)
	return "failed"
}

// refusalBusy is the sign-in the password gate turned away for load; the
// response says when to try again.
const refusalBusy = "busy"

func (h *StudioOAuthHandler) refuse(w http.ResponseWriter, r *http.Request, origin, reason string) {
	if reason == refusalBusy {
		w.Header().Set(headerRetryAfter, strconv.Itoa(passwordBusyRetrySeconds))
	}
	http.Redirect(w, r, origin+"/login?"+url.Values{"oauth_error": {reason}}.Encode(), http.StatusFound)
}

// accountFor returns the Studio account for a provider identity: the one
// already linked, else the one using the same address (linked now), else a
// new account created under the same rules as password sign-up. created
// reports the last case, whose invite, if any, has then already been spent.
func (h *StudioOAuthHandler) accountFor(ctx context.Context, identity studiooauth.Identity, inviteHash string) (*domain.User, bool, error) {
	user, err := h.identities.FindUserByIdentity(ctx, identity.Provider, identity.Subject)
	if err != nil {
		return nil, false, err
	}
	if user == nil {
		user, err = h.identities.FindUserByEmail(ctx, identity.Email)
		if err != nil {
			return nil, false, err
		}
		if user != nil {
			return h.linkExisting(ctx, user, identity)
		}
		return h.createFromIdentity(ctx, identity, inviteHash)
	}
	if err := h.refuseUnusable(ctx, user); err != nil {
		return nil, false, err
	}
	return user, false, nil
}

// refuseUnusable refuses an account no provider sign-in may open.
func (h *StudioOAuthHandler) refuseUnusable(ctx context.Context, user *domain.User) error {
	if user.IsService() {
		return signInRefusal("account_conflict")
	}
	if user.Active {
		return nil
	}
	reason, err := h.auth.inactiveReason(ctx, user)
	if err != nil {
		return err
	}
	return reason.oauth
}

func (h *StudioOAuthHandler) linkExisting(ctx context.Context, user *domain.User, identity studiooauth.Identity) (*domain.User, bool, error) {
	if err := h.refuseUnusable(ctx, user); err != nil {
		return nil, false, err
	}
	if user.EmailVerifiedAt == nil {
		if err := h.discardUnprovenCredentials(ctx, user); err != nil {
			return nil, false, err
		}
	}
	if err := h.identities.LinkStudioIdentity(auth.Stamp(ctx, user), identity.Provider, identity.Subject, user.ID, identity.Email); err != nil {
		return nil, false, err
	}
	// Mailed as soon as the link exists, whatever becomes of the rest of this sign-in.
	if h.linkedMail != nil {
		h.linkedMail.SignInLinked(user, identity.Provider, h.supportEmail, user.EmailVerifiedAt == nil)
	}
	if user.EmailVerifiedAt == nil {
		if err := h.auth.verifier.MarkVerified(ctx, user.ID); err != nil {
			return nil, false, err
		}
		now := time.Now()
		user.EmailVerifiedAt = &now
	}
	return user, false, nil
}

// discardUnprovenCredentials replaces the password and revokes the sessions
// of an account whose address was never proven: whoever registered it may not
// own the address the provider has just proven.
func (h *StudioOAuthHandler) discardUnprovenCredentials(ctx context.Context, user *domain.User) error {
	hash, err := unusablePasswordHash(ctx)
	if err != nil {
		return err
	}
	// One write for the hash and the no-password mark; if it fails the sign-in does.
	if err := h.identities.DiscardUserPassword(ctx, user.ID, hash); err != nil {
		return err
	}
	// The write moved the account's generation: what this sign-in saves next carries the new one.
	renewed, err := h.auth.userStore.FindUserByID(ctx, user.ID)
	if err != nil || renewed == nil {
		return errors.Join(errors.New("read the account after discarding its password"), err)
	}
	user.CredentialGeneration = renewed.CredentialGeneration
	tokens, err := h.auth.tokenStore.ListTokensByUser(ctx, user.ID)
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if err := h.auth.tokenStore.DeleteToken(ctx, token.TokenHash); err != nil {
			return err
		}
	}
	return nil
}

// markPasswordless records that a new account holds no password anyone
// knows. A mark that cannot be written is only logged: the account is then
// asked for a password it does not have, which is the stricter side.
func (h *StudioOAuthHandler) markPasswordless(ctx context.Context, userID string) {
	if err := h.identities.MarkStudioPasswordless(ctx, userID); err != nil {
		log.Printf("ERROR: mark account %s as having no password: %v", safeLog(userID), err)
	}
}

// unusablePasswordHash hashes a random secret nobody holds, so the account
// signs in only through its provider until a reset sets a password.
func unusablePasswordHash(ctx context.Context) (string, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	return auth.HashPassword(ctx, hex.EncodeToString(secret))
}

func (h *StudioOAuthHandler) createFromIdentity(ctx context.Context, identity studiooauth.Identity, inviteHash string) (*domain.User, bool, error) {
	if err := h.checkSignUp(ctx, identity.Email, inviteHash); err != nil {
		return nil, false, err
	}
	user, err := h.newUser(ctx, identity.Email)
	if err != nil {
		return nil, false, err
	}
	if err := h.auth.userStore.CreateUser(ctx, user); err != nil {
		return nil, false, err
	}
	if err := h.identities.LinkStudioIdentity(auth.Stamp(ctx, user), identity.Provider, identity.Subject, user.ID, identity.Email); err != nil {
		_ = h.auth.userStore.DeleteUser(ctx, user.ID)
		return nil, false, err
	}
	h.markPasswordless(ctx, user.ID)
	if inviteHash == "" {
		return user, true, nil
	}
	if _, err := h.auth.joinInvitedOrg(ctx, inviteHash, user); err != nil {
		log.Printf("WARN: studio sign-up: invite not accepted: %v", err)
		return nil, false, signInRefusal(inviteErrorCode(err))
	}
	return user, true, nil
}

// checkSignUp applies password sign-up's rules to a new provider account.
func (h *StudioOAuthHandler) checkSignUp(ctx context.Context, address, inviteHash string) error {
	users, err := h.auth.userStore.FindAllUsers(ctx)
	if err != nil {
		return err
	}
	if len(domain.HumanUsers(users)) == 0 {
		return signInRefusal("setup_required")
	}
	if err := h.auth.checkOAuthEmail(ctx, address); err != nil {
		return err
	}
	if inviteHash == "" {
		if h.auth.inviteOnly {
			return signInRefusal("invite_only")
		}
		return h.auth.spendOAuthSignup(ctx)
	}
	if h.auth.orgStore == nil {
		return signInRefusal("invite_invalid")
	}
	invite, err := h.auth.orgStore.FindPendingInviteByToken(ctx, inviteHash, time.Now())
	if err != nil || !strings.EqualFold(invite.Email, address) {
		return signInRefusal("invite_invalid")
	}
	return nil
}

var usernameUnsafe = regexp.MustCompile(`[^a-z0-9_-]+`)

// newUser builds a verified account whose username is derived from the
// address. It has no usable password; the owner can set one by reset.
func (h *StudioOAuthHandler) newUser(ctx context.Context, address string) (*domain.User, error) {
	username, err := h.freeUsername(ctx, address)
	if err != nil {
		return nil, err
	}
	hash, err := unusablePasswordHash(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	return &domain.User{
		ID: auth.GenerateID(), Username: username, Email: address, PasswordHash: hash,
		Role: "user", Active: true, Kind: domain.UserKindHuman, EmailVerifiedAt: &now, CreatedAt: &now,
	}, nil
}

func (h *StudioOAuthHandler) freeUsername(ctx context.Context, address string) (string, error) {
	local, _, _ := strings.Cut(strings.ToLower(address), "@")
	base := strings.Trim(usernameUnsafe.ReplaceAllString(local, "-"), "-")
	if base == "" {
		base = "user"
	}
	candidate := base
	for attempt := 0; attempt < 20; attempt++ {
		existing, err := h.auth.userStore.FindUserByUsername(ctx, candidate)
		if err != nil {
			return "", err
		}
		if existing == nil {
			return candidate, nil
		}
		suffix := make([]byte, 3)
		if _, err := rand.Read(suffix); err != nil {
			return "", err
		}
		candidate = base + "-" + hex.EncodeToString(suffix)
	}
	return "", errors.New("no free username")
}
