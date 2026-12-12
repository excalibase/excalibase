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
	"github.com/excalibase/provisioning-poc/internal/features"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
)

const (
	auditActionTokenCreate  = "token.create"
	auditActionTokenRevoke  = "token.revoke"
	auditActionTokenRotate  = "token.rotate"
	auditResourceToken      = "access_token"
	maxRotationGraceSeconds = int(domain.MaxRotationGrace / time.Second)
	errTokenNotFound        = "token not found"
	auditPolicyID           = "policyId"
)

// createTokenRequest is the body of POST /api/auth/tokens. ProjectID and
// Scopes are optional: omitted = an unbound, all-purpose PAT (EXC-323).
type createTokenRequest struct {
	Name string `json:"name"`
	// ExpiresIn is "30d", "12h", "never" or empty (default 90d).
	ExpiresIn string `json:"expiresIn"`
	// ExpiresInDays is the lifetime in days, 1 to 365, as site tokens take
	// it (EXC-650); it may not be given beside ExpiresIn.
	ExpiresInDays *int     `json:"expiresInDays"`
	ProjectID     string   `json:"projectId"`
	Scopes        []string `json:"scopes"`
	// UserID mints the token for another user. Platform admins only, and only
	// for a service principal — handing an admin a human's fresh secret would
	// be a silent credential grant.
	UserID string `json:"userId"`
	// Permissions turns the token into a capability token (EXC-365). Platform
	// admins only, and required when minting for a service principal.
	Permissions []string `json:"permissions"`
	// PolicyID narrows the new access key by a custom policy of one org (EXC-981).
	PolicyID string `json:"policyId"`
}

type rotateTokenRequest struct {
	// GraceSeconds keeps the old secret valid for a short overlap so callers
	// can swap credentials without a hard cut. 0 (default) revokes at once.
	GraceSeconds int `json:"graceSeconds"`
}

func (h *AuthHandler) ListTokens(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, errNotAuthenticated, http.StatusUnauthorized)
		return
	}
	tokens, err := h.tokenStore.ListTokensByUser(r.Context(), user.ID)
	if err != nil {
		httpError(w, "failed to list tokens", http.StatusInternalServerError)
		return
	}
	writeJSON(w, personalTokenViews(keysOfCallerPolicy(auth.GetToken(r.Context()), tokens)))
}

// personalTokenView is one personal access token as Studio lists it (EXC-536).
// ID is the route identifier revoke and rotate take: a one-way digest of the
// secret, never the secret itself.
type personalTokenView struct {
	ID string `json:"id"`
	// AccessKeyID is the public ID of an access key; empty on a legacy token.
	AccessKeyID string     `json:"accessKeyId,omitempty"`
	TokenPrefix string     `json:"tokenPrefix"`
	Name        string     `json:"name"`
	Scopes      string     `json:"scopes"`
	ProjectID   string     `json:"projectId,omitempty"`
	CreatedAt   *time.Time `json:"createdAt,omitempty"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	LastUsed    *time.Time `json:"lastUsed,omitempty"`
	PolicyID    string     `json:"policyId,omitempty"`
}

// personalTokenViews drops browser sessions and capability tokens: the first
// are sign-ins, not credentials a person manages, and the second belong to
// service principals.
func personalTokenViews(tokens []*domain.AccessToken) []personalTokenView {
	views := make([]personalTokenView, 0, len(tokens))
	for _, t := range tokens {
		if auth.IsSessionToken(t) || auth.IsCapabilityToken(t) || t.IsRevoked() {
			continue
		}
		views = append(views, personalTokenView{
			ID: t.TokenHash, AccessKeyID: t.KeyID, TokenPrefix: t.TokenPrefix, Name: t.Name, Scopes: t.Scopes,
			ProjectID: t.ProjectID, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, LastUsed: t.LastUsed, PolicyID: t.PolicyRef,
		})
	}
	return views
}

func (h *AuthHandler) CreateToken(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, errNotAuthenticated, http.StatusUnauthorized)
		return
	}
	req, ok := h.decodeCreateToken(w, r, user)
	if !ok {
		return
	}
	raw, token, err := h.issueToken(r.Context(), req)
	if err != nil {
		writeIssueError(w, err)
		return
	}
	h.auditToken(r, auditActionTokenCreate, token, map[string]interface{}{
		"name": token.Name, "scopes": token.Scopes, "projectId": token.ProjectID,
		"permissions": token.Permissions, "expiresAt": token.ExpiresAt, "createdBy": user.ID,
		auditPolicyID: token.PolicyRef,
	})
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, issuedTokenResponse(raw, token))
}

// writeIssueError answers a failed create: the key cap is a 409 that says what
// to do, a store that cannot enforce it is a 503, anything else a plain 500.
func writeIssueError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrAccessKeyLimit):
		httpError(w, fmt.Sprintf("you already hold %d active access keys: revoke one, then create another", domain.MaxActiveAccessKeys), http.StatusConflict)
	case errors.Is(err, errKeyCapUnavailable):
		httpError(w, "access keys are unavailable on this platform", http.StatusServiceUnavailable)
	case errors.Is(err, storage.ErrPolicyNotFound):
		httpError(w, errPolicyNotFound, http.StatusNotFound)
	default:
		httpError(w, safeError(err), http.StatusInternalServerError)
	}
}

var errKeyCapUnavailable = errors.New("the token store cannot enforce the access key limit")

// tokenSpec is a validated createTokenRequest: canonical scopes, parsed
// lifetime and a project the caller is allowed to bind to.
type tokenSpec struct {
	userID, name, scopes, projectID string
	permissions                     []string
	lifetime                        auth.PATLifetime
	// accessKey asks for an access key rather than a legacy bearer token.
	accessKey bool
	// replacesKey marks a rotation: the new key takes the slot of the old one.
	replacesKey bool
	// policyRef and policyOrgID are the key's own policy and its org; empty for a full key.
	policyRef, policyOrgID string
}

// decodeCreateToken parses and validates a token-creation body. On refusal
// it writes the response and returns false: 400 for a malformed body, scope
// or lifetime, 404 when the project to bind to is not visible to the caller.
func (h *AuthHandler) decodeCreateToken(w http.ResponseWriter, r *http.Request, user *domain.User) (tokenSpec, bool) {
	var req createTokenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return tokenSpec{}, false
	}
	if req.Name == "" {
		httpError(w, "token name is required", http.StatusBadRequest)
		return tokenSpec{}, false
	}
	scopes, err := auth.NormalizeScopes(req.Scopes)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return tokenSpec{}, false
	}
	lifetime, err := requestedLifetime(req)
	if err != nil {
		httpError(w, err.Error(), http.StatusBadRequest)
		return tokenSpec{}, false
	}
	if req.ProjectID != "" && !h.callerCanSeeProject(r, user, req.ProjectID) {
		httpError(w, "project not found", http.StatusNotFound)
		return tokenSpec{}, false
	}
	caller := auth.GetToken(r.Context())
	if err := restrictToCallerToken(caller, req.ProjectID, scopes, wantedKeyPolicy(caller, req.PolicyID)); err != nil {
		httpError(w, err.message, err.status)
		return tokenSpec{}, false
	}
	if err := restrictCapabilityMint(caller, req); err != nil {
		httpError(w, err.message, err.status)
		return tokenSpec{}, false
	}
	if err := h.bindDelegatedMint(r.Context(), caller, req); err != nil {
		httpError(w, err.message, err.status)
		return tokenSpec{}, false
	}
	spec := tokenSpec{userID: user.ID, name: req.Name, scopes: scopes, projectID: req.ProjectID, lifetime: lifetime}
	if err := h.resolveSubjectAndPolicy(r, user, caller, req, &spec); err != nil {
		httpError(w, err.message, err.status)
		return tokenSpec{}, false
	}
	if err := h.chooseCredential(r.Context(), &spec); err != nil {
		httpError(w, err.message, err.status)
		return tokenSpec{}, false
	}
	return spec, true
}

// SetAccessKeyFlags turns on minting access keys for new personal tokens
// (FEATURE_ACCESSKEYS). Unset, every new token is a legacy bearer token.
func (h *AuthHandler) SetAccessKeyFlags(flags features.Flags) { h.accessKeyFlags = flags }

// accessKeyStore returns the token store's access-key half, or nil when the
// store only knows legacy tokens.
func (h *AuthHandler) accessKeyStore() storage.AccessKeyStore {
	keys, _ := h.tokenStore.(storage.AccessKeyStore)
	return keys
}

// IsAccessKey reports whether the stored credential with that hash is an
// access key. A missing credential or a store error reads as not one.
func (h *AuthHandler) IsAccessKey(ctx context.Context, tokenHash string) bool {
	tok, err := h.tokenStore.FindByTokenHash(ctx, tokenHash)
	return err == nil && tok != nil && tok.IsAccessKey()
}

// chooseCredential decides whether a new token is an access key: only when the
// flag is on and the store can hold one. A service principal's capability token
// stays a bearer token, since the install scripts handle that form. An access
// key must expire.
func (h *AuthHandler) chooseCredential(ctx context.Context, spec *tokenSpec) *refusal {
	if len(spec.permissions) > 0 || h.accessKeyStore() == nil || !features.Enabled(ctx, h.accessKeyFlags, features.AccessKeys) {
		return nil
	}
	if spec.lifetime.Never {
		return &refusal{http.StatusBadRequest, "an access key must expire: give expiresIn up to 365d"}
	}
	spec.accessKey = true
	return nil
}

// requestedLifetime reads expiresIn or expiresInDays, never both.
func requestedLifetime(req createTokenRequest) (auth.PATLifetime, error) {
	if req.ExpiresInDays == nil {
		return auth.ParseExpiresIn(req.ExpiresIn)
	}
	if req.ExpiresIn != "" {
		return auth.PATLifetime{}, errors.New("give expiresIn or expiresInDays, not both")
	}
	days := *req.ExpiresInDays
	if days < 1 || days > int(auth.MaxPATLifetime/(24*time.Hour)) {
		return auth.PATLifetime{}, errors.New("expiresInDays must be between 1 and 365")
	}
	return auth.ParseExpiresIn(strconv.Itoa(days) + "d")
}

// refusal is a handler-level rejection carrying the status it maps to.
type refusal struct {
	status  int
	message string
}

func (e *refusal) Error() string { return e.message }

// restrictToCallerToken keeps a personal access token from minting a broader
// one (EXC-396). A PAT that could widen its own project binding or scopes
// would make the narrow token it was issued as meaningless — the CI credential
// bound to one project and to reads would be a full-account credential.
//
// PATs may still mint PATs: the documented install path mints the long-lived
// platform-services token with an operator PAT
// (docs/deployment/production-k8s-runbook.md §3.4). Subsetting keeps that
// working while closing the escalation.
//
// A session-authenticated request is the user acting directly and is
// unrestricted; so is a legacy all-purpose PAT, which carries no restriction
// to preserve. A request with no resolvable token is refused rather than
// waved through.
func restrictToCallerToken(caller *domain.AccessToken, projectID, scopes, subjectPolicy string) *refusal {
	if caller == nil {
		return &refusal{http.StatusForbidden, "the authenticating token could not be resolved"}
	}
	if auth.IsSessionToken(caller) {
		return nil
	}
	if refused := restrictToCallerPolicy(caller, subjectPolicy); refused != nil {
		return refused
	}
	if !auth.ProjectBindingWithin(projectID, caller.ProjectID) {
		return &refusal{http.StatusForbidden, "a project-bound token may only mint tokens bound to the same project"}
	}
	if !auth.ScopesSubsetOf(scopes, caller.Scopes) {
		return &refusal{http.StatusForbidden, "a token may not mint a token with scopes it does not hold"}
	}
	return nil
}

// restrictCapabilityMint keeps a narrowed PAT from minting a service
// credential. A capability token carries platform permissions that no scope
// or project binding on the minting token bounds, so the subset rule above
// has nothing to subset: a CI PAT confined to reads on one project would
// still walk away with a token that reads every project's vault secrets.
// Only a session or an unrestricted token — the user acting with their full
// authority — may open that door, whatever their role allows.
func restrictCapabilityMint(caller *domain.AccessToken, req createTokenRequest) *refusal {
	if auth.IsCapabilityToken(caller) {
		return nil // bound by bindDelegatedMint
	}
	if req.UserID == "" && len(req.Permissions) == 0 {
		return nil
	}
	if auth.IsUnrestrictedCredential(caller) {
		return nil
	}
	return &refusal{http.StatusForbidden, "a restricted token may not mint a service account token"}
}

// errSSHBastionGrant refuses a human mint or rotation of the bastion's grants:
// only the bootstrap principal issues them, and only to the bastion (EXC-966).
var errSSHBastionGrant = &refusal{http.StatusForbidden, "the SSH bastion's permissions are issued to its own service account by the bootstrap job only"}

// SetServiceTokenCeilings sets, per service principal, the widest permission
// list a service token that manages it may mint or rotate (EXC-485).
func (h *AuthHandler) SetServiceTokenCeilings(ceilings map[string][]string) {
	h.ceilings = ceilings
}

// withinCeiling reports whether every permission is delegable and covered by
// the principal's ceiling.
func (h *AuthHandler) withinCeiling(principal string, permissions []string) bool {
	ceiling := &domain.AccessToken{Permissions: h.ceilings[principal]}
	for _, raw := range permissions {
		wanted, err := auth.ParseCapability(raw)
		if err != nil || !auth.Delegable(wanted) || !auth.TokenGrants(ceiling, wanted) {
			return false
		}
		if auth.ReservedForSSHBastion(wanted) && principal != domain.SSHBastionPrincipal {
			return false
		}
	}
	return len(permissions) > 0
}

// bindDelegatedMint is the only way a capability token mints anything
// (EXC-485): a token for a service principal it manages, carrying only
// permissions within that principal's configured ceiling. Anything else — above all a
// plain PAT for itself, which would be a platform_admin credential with no
// permission list — is refused. Non-capability callers are not affected.
func (h *AuthHandler) bindDelegatedMint(ctx context.Context, caller *domain.AccessToken, req createTokenRequest) *refusal {
	if !auth.IsCapabilityToken(caller) {
		return nil
	}
	forbidden := &refusal{http.StatusForbidden, "a service token may only mint tokens for a service principal it manages, within its own permissions"}
	if req.UserID == "" || req.ProjectID != "" || len(req.Permissions) == 0 {
		return forbidden
	}
	subject, _ := h.userStore.FindUserByID(ctx, req.UserID)
	if !subject.IsService() || !auth.TokenGrants(caller, auth.ManageServiceTokensCapability(subject.Username)) {
		return forbidden
	}
	if !h.withinCeiling(subject.Username, req.Permissions) {
		return forbidden
	}
	return nil
}

// managedOwner returns the service principal owning tok when the capability
// token caller manages it, or nil.
func (h *AuthHandler) managedOwner(ctx context.Context, caller, tok *domain.AccessToken) *domain.User {
	if !auth.IsCapabilityToken(caller) || h.userStore == nil {
		return nil
	}
	owner, _ := h.userStore.FindUserByID(ctx, tok.UserID)
	if !owner.IsService() || !auth.TokenGrants(caller, auth.ManageServiceTokensCapability(owner.Username)) {
		return nil
	}
	return owner
}

// managesOwner reports whether caller may revoke tok. Revoking only removes
// authority, so a drifted token outside the ceiling can still be retired.
func (h *AuthHandler) managesOwner(ctx context.Context, caller, tok *domain.AccessToken) bool {
	return h.managedOwner(ctx, caller, tok) != nil
}

// mayRotateManaged reports whether caller may rotate tok: rotation hands back
// a fresh secret, so tok must also stay within its principal's ceiling.
func (h *AuthHandler) mayRotateManaged(ctx context.Context, caller, tok *domain.AccessToken) bool {
	owner := h.managedOwner(ctx, caller, tok)
	return owner != nil && h.withinCeiling(owner.Username, tok.Permissions)
}

// restrictCapabilityRotation applies the same rule to rotation, which returns
// a fresh secret for an existing token and is therefore a mint of the same
// authority under another name. A capability token may rotate itself — it
// gains nothing it did not already hold — or the token of a service principal
// it manages (managed, EXC-485) — and nothing else.
func restrictCapabilityRotation(caller, subject *domain.AccessToken, managed bool) *refusal {
	if caller != nil && subject != nil && caller.TokenHash == subject.TokenHash {
		return nil
	}
	if managed {
		return nil
	}
	if subject != nil && auth.AnyReservedForSSHBastion(subject.Permissions) {
		return errSSHBastionGrant
	}
	if auth.IsCapabilityToken(caller) {
		return &refusal{http.StatusForbidden, "a capability token may only rotate itself"}
	}
	if !auth.IsCapabilityToken(subject) {
		return nil
	}
	if auth.IsUnrestrictedCredential(caller) {
		return nil
	}
	return &refusal{http.StatusForbidden, "a restricted token may not rotate a service account token"}
}

// resolveTokenSubject applies the service-principal rules on top of a normal
// self-minted PAT: only a platform admin may name another user or attach a
// permission list, the named user must be a service principal, and a service
// principal's token must always carry a permission list — an unbounded token
// on a platform_admin service identity would be a full-platform credential.
func (h *AuthHandler) resolveTokenSubject(r *http.Request, caller *domain.User, req createTokenRequest, spec *tokenSpec) *refusal {
	if req.UserID == "" && len(req.Permissions) == 0 {
		return nil
	}
	if !auth.HasPermission(caller.Role, auth.PermManageUsers) {
		return &refusal{http.StatusForbidden, "only a platform admin may mint a token for a service account"}
	}
	if req.UserID == "" {
		return &refusal{http.StatusBadRequest, "permissions require userId naming a service account"}
	}
	subject, _ := h.userStore.FindUserByID(r.Context(), req.UserID)
	if subject == nil || !subject.IsService() {
		return &refusal{http.StatusBadRequest, "userId must name a service account"}
	}
	permissions, err := auth.NormalizeCapabilities(req.Permissions)
	if err != nil {
		return &refusal{http.StatusBadRequest, err.Error()}
	}
	if len(permissions) == 0 {
		return &refusal{http.StatusBadRequest, "a service account token requires at least one permission"}
	}
	// A capability caller got here through bindDelegatedMint, whose ceiling
	// gives the bastion's grants to the bastion alone; a human never mints them.
	if auth.AnyReservedForSSHBastion(permissions) && !auth.IsCapabilityToken(auth.GetToken(r.Context())) {
		return errSSHBastionGrant
	}
	spec.userID = subject.ID
	spec.permissions = permissions
	return nil
}

// callerCanSeeProject applies the same binding as the project routes: a PAT
// may only be bound to a project the caller (and the caller's current token)
// can reach. Fails closed when the stores are not wired.
func (h *AuthHandler) callerCanSeeProject(r *http.Request, user *domain.User, projectID string) bool {
	if h.instanceStore == nil || h.orgStore == nil {
		return false
	}
	ctx := r.Context()
	return custommw.ResolveProjectAccess(ctx, user, auth.GetToken(ctx), projectID, h.instanceStore, h.orgStore) != nil
}

// issueToken mints and persists a PAT bound to userID (and, when projectID
// is set, confined to that project). The raw secret is returned exactly once
// and never stored.
func (h *AuthHandler) issueToken(ctx context.Context, spec tokenSpec) (string, *domain.AccessToken, error) {
	raw, token, err := newIssuedToken(spec)
	if err != nil {
		return "", nil, err
	}
	if err := h.storeToken(ctx, token, spec); err != nil {
		return "", nil, err
	}
	return raw, token, nil
}

// newIssuedToken mints the credential and its row, without storing it.
func newIssuedToken(spec tokenSpec) (string, *domain.AccessToken, error) {
	raw, identity, err := newCredential(spec.accessKey, spec.policyRef != "")
	if err != nil {
		return "", nil, err
	}
	now := time.Now()
	return raw, &domain.AccessToken{
		TokenHash:   identity.TokenHash,
		TokenPrefix: identity.TokenPrefix,
		KeyID:       identity.KeyID,
		SecretHash:  identity.SecretHash,
		UserID:      spec.userID,
		Name:        spec.name,
		Scopes:      spec.scopes,
		ProjectID:   spec.projectID,
		Permissions: spec.permissions,
		CreatedAt:   &now,
		ExpiresAt:   spec.lifetime.ExpiryFrom(now),
		PolicyRef:   spec.policyRef,
		PolicyOrgID: spec.policyOrgID,
	}, nil
}

// storeToken saves a new credential. A new access key takes a slot under the
// cap; a rotation replaces a key and a legacy token is not counted. A store
// that cannot enforce the cap refuses the key rather than skip the cap.
func (h *AuthHandler) storeToken(ctx context.Context, token *domain.AccessToken, spec tokenSpec) error {
	if !spec.accessKey || spec.replacesKey {
		return h.tokenStore.CreateToken(ctx, token)
	}
	capped, ok := h.tokenStore.(storage.CappedAccessKeyStore)
	if !ok {
		return errKeyCapUnavailable
	}
	return capped.CreateAccessKeyCapped(ctx, token, domain.MaxActiveAccessKeys)
}

// credentialIdentity is what a new credential stores about itself.
type credentialIdentity struct{ TokenHash, TokenPrefix, KeyID, SecretHash string }

// newCredential mints a legacy bearer token, or an access key whose row is
// keyed by its public ID. It returns the raw bearer string to show once.
func newCredential(accessKey, withPolicy bool) (string, credentialIdentity, error) {
	if !accessKey {
		raw := auth.GenerateToken()
		return raw, credentialIdentity{TokenHash: auth.HashToken(raw), TokenPrefix: auth.TokenPrefix(raw)}, nil
	}
	key, err := auth.GenerateAccessKey()
	if err != nil {
		return "", credentialIdentity{}, err
	}
	return key.Raw, credentialIdentity{
		TokenHash: key.KeyID, TokenPrefix: key.KeyID, KeyID: key.KeyID, SecretHash: auth.HashKeySecret(key.Secret, withPolicy),
	}, nil
}

func issuedTokenResponse(raw string, token *domain.AccessToken) map[string]interface{} {
	resp := issuedTokenFields(raw, token)
	if token.IsAccessKey() {
		_, secret, _ := auth.ParseAccessKey(raw)
		resp["accessKeyId"] = token.KeyID
		resp["secretAccessKey"] = secret // returned once
	}
	return resp
}

func issuedTokenFields(raw string, token *domain.AccessToken) map[string]interface{} {
	return map[string]interface{}{
		"token":       raw, // returned once
		"prefix":      token.TokenPrefix,
		"name":        token.Name,
		"scopes":      token.Scopes,
		"projectId":   token.ProjectID,
		"permissions": token.Permissions,
		"expiresAt":   token.ExpiresAt,
		auditPolicyID: token.PolicyRef,
	}
}

func (h *AuthHandler) RevokeToken(w http.ResponseWriter, r *http.Request) {
	tok, ok := h.tokenForCaller(w, r)
	if !ok {
		return
	}
	// A narrowed PAT may not revoke a broader sibling: a leaked CI token
	// would otherwise be able to cut off its owner's other credentials.
	if caller := auth.GetToken(r.Context()); !auth.IsCapabilityToken(caller) {
		if err := restrictToCallerToken(caller, tok.ProjectID, tok.Scopes, tok.PolicyRef); err != nil {
			httpError(w, "a token may not revoke a token broader than itself", err.status)
			return
		}
	}
	if err := h.retireNow(r.Context(), tok); err != nil {
		httpError(w, "revoke failed", http.StatusInternalServerError)
		return
	}
	h.auditToken(r, auditActionTokenRevoke, tok, map[string]interface{}{
		"name": tok.Name, "revokedBy": auth.GetUser(r.Context()).ID,
	})
	writeJSON(w, map[string]string{"status": "revoked"})
}

// RotateToken re-issues the PAT named by {tokenHash} with the same owner,
// name, scopes, project binding and lifetime (measured from now), then retires the old
// secret — immediately, or after graceSeconds (max 3600). Only the owner may
// rotate: handing an admin another user's fresh secret would be a
// credential grant, which revoke-then-reissue already covers explicitly.
func (h *AuthHandler) RotateToken(w http.ResponseWriter, r *http.Request) {
	tok, ok := h.tokenForCaller(w, r)
	if !ok {
		return
	}
	// A metrics key is renewed by its project's Admins, not by its owner (EXC-657).
	if auth.IsMetricsKey(tok) {
		httpError(w, "a metrics key is renewed from its project: revoke it and create another", http.StatusForbidden)
		return
	}
	// Rotation returns a fresh secret for tok, so the same rules that govern
	// creation govern this door too.
	caller := auth.GetToken(r.Context())
	if err := restrictToCallerToken(caller, tok.ProjectID, tok.Scopes, tok.PolicyRef); err != nil {
		httpError(w, err.message, err.status)
		return
	}
	if err := restrictCapabilityRotation(caller, tok, h.mayRotateManaged(r.Context(), caller, tok)); err != nil {
		httpError(w, err.message, err.status)
		return
	}
	grace, ok := decodeGrace(w, r)
	if !ok {
		return
	}
	raw, fresh, previousExpiry, err := h.reissueToken(r.Context(), tok, grace)
	if err != nil {
		h.writeRotationFailure(w, err)
		return
	}
	h.auditRotation(r, tok, fresh, grace)

	resp := issuedTokenResponse(raw, fresh)
	resp["previousExpiresAt"] = previousExpiry
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, resp)
}

// rotationSpec is the new credential for a rotation: same owner, name, scopes,
// project and lifetime, measured from now.
func rotationSpec(tok *domain.AccessToken, accessKey bool) tokenSpec {
	return tokenSpec{
		userID: tok.UserID, name: tok.Name, scopes: tok.Scopes, projectID: tok.ProjectID,
		permissions: tok.Permissions, lifetime: auth.LifetimeOf(tok), accessKey: accessKey, replacesKey: true,
		policyRef: tok.PolicyRef, policyOrgID: tok.PolicyOrgID,
	}
}

// reissueToken mints the replacement and retires tok. An access key is always
// rotated as one store step under the per-owner lock, whatever the flag says;
// a store that cannot do that refuses. Anything else is created, then retired.
func (h *AuthHandler) reissueToken(ctx context.Context, tok *domain.AccessToken, grace time.Duration) (string, *domain.AccessToken, *time.Time, error) {
	if tok.IsAccessKey() {
		rotator, ok := h.tokenStore.(storage.RotatingAccessKeyStore)
		if !ok {
			return "", nil, nil, errKeyCapUnavailable
		}
		return h.rotateAccessKey(ctx, rotator, tok, grace)
	}
	raw, fresh, err := h.issueToken(ctx, rotationSpec(tok, false))
	if err != nil {
		return "", nil, nil, err
	}
	previousExpiry, err := h.retireToken(ctx, tok, grace)
	if err != nil {
		return "", nil, nil, errRotationIncomplete
	}
	return raw, fresh, previousExpiry, nil
}

var errRotationIncomplete = errors.New("rotation incomplete: old token not retired")

func (h *AuthHandler) rotateAccessKey(ctx context.Context, rotator storage.RotatingAccessKeyStore, tok *domain.AccessToken, grace time.Duration) (string, *domain.AccessToken, *time.Time, error) {
	raw, fresh, err := newIssuedToken(rotationSpec(tok, true))
	if err != nil {
		return "", nil, nil, err
	}
	previousExpiry, err := rotator.RotateAccessKey(ctx, tok.KeyID, fresh, grace, domain.MaxActiveAccessKeys)
	if err != nil {
		return "", nil, nil, err
	}
	return raw, fresh, previousExpiry, nil
}

func (h *AuthHandler) writeRotationFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrAccessKeyNotRotatable), errors.Is(err, storage.ErrPolicyNotFound):
		httpError(w, errTokenNotFound, http.StatusNotFound)
	case errors.Is(err, storage.ErrAccessKeyLimit):
		httpError(w, "you hold too many access keys to keep the old key during a grace period: rotate with no grace, or wait for the grace period of an earlier rotation to end", http.StatusConflict)
	case errors.Is(err, storage.ErrAccessKeyEnding):
		httpError(w, "this key is about to expire; create a new one", http.StatusConflict)
	case errors.Is(err, errKeyCapUnavailable):
		httpError(w, "access keys are unavailable on this platform", http.StatusServiceUnavailable)
	case errors.Is(err, errRotationIncomplete):
		httpError(w, err.Error(), http.StatusInternalServerError)
	default:
		httpError(w, safeError(err), http.StatusInternalServerError)
	}
}

// tokenForCaller resolves {tokenHash} and enforces ownership. It writes the
// error response itself and returns ok=false when the caller may not act.
func (h *AuthHandler) tokenForCaller(w http.ResponseWriter, r *http.Request) (*domain.AccessToken, bool) {
	caller := auth.GetUser(r.Context())
	if caller == nil {
		httpError(w, errNotAuthenticated, http.StatusUnauthorized)
		return nil, false
	}
	tok, err := h.tokenStore.FindByTokenHash(r.Context(), chi.URLParam(r, "tokenHash"))
	if err != nil || tok == nil || tok.IsRevoked() {
		httpError(w, errTokenNotFound, http.StatusNotFound)
		return nil, false
	}
	owner := tok.UserID == caller.ID
	callerToken := auth.GetToken(r.Context())
	if auth.IsCapabilityToken(callerToken) && !owner {
		// A service token acts only on the tokens of the principals it
		// manages, whatever role its own principal carries (EXC-485).
		if !h.managesOwner(r.Context(), callerToken, tok) {
			httpError(w, "forbidden", http.StatusForbidden)
			return nil, false
		}
		return tok, true
	}
	// Only a service principal's token is an admin's to touch. Another
	// customer's token is revoked through the console, with a reason (EXC-757).
	admin := h.ownedByService(r.Context(), tok) && auth.HasPermission(caller.Role, auth.PermManageUsers)
	if !owner && !admin {
		httpError(w, "forbidden", http.StatusForbidden)
		return nil, false
	}
	return tok, true
}

// ownedByService reports whether the token belongs to a service principal.
// Rotating one hands the caller a fresh secret, which is the point for a
// service identity (the rotation job is an admin) but would be a silent
// credential grant for a human — so admins may rotate only these.
func (h *AuthHandler) ownedByService(ctx context.Context, tok *domain.AccessToken) bool {
	if h.userStore == nil {
		return false
	}
	owner, _ := h.userStore.FindUserByID(ctx, tok.UserID)
	return owner.IsService()
}

// decodeGrace reads an optional JSON body; an empty body means no grace.
func decodeGrace(w http.ResponseWriter, r *http.Request) (time.Duration, bool) {
	var req rotateTokenRequest
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			httpError(w, "invalid request body", http.StatusBadRequest)
			return 0, false
		}
	}
	if req.GraceSeconds < 0 || req.GraceSeconds > maxRotationGraceSeconds {
		httpError(w, fmt.Sprintf("graceSeconds must be between 0 and %d", maxRotationGraceSeconds), http.StatusBadRequest)
		return 0, false
	}
	return time.Duration(req.GraceSeconds) * time.Second, true
}

// retireNow ends a credential at once. An access key is marked revoked and its
// row kept, for audit and last_used; a legacy token is deleted as before.
func (h *AuthHandler) retireNow(ctx context.Context, tok *domain.AccessToken) error {
	if keys := h.accessKeyStore(); tok.IsAccessKey() && keys != nil {
		return keys.RevokeAccessKey(ctx, tok.KeyID, time.Now())
	}
	return h.tokenStore.DeleteToken(ctx, tok.TokenHash)
}

// retireToken deletes the old token, or shortens it to the grace window.
// The window never extends an expiry that was already sooner.
func (h *AuthHandler) retireToken(ctx context.Context, old *domain.AccessToken, grace time.Duration) (*time.Time, error) {
	if grace == 0 {
		return nil, h.retireNow(ctx, old)
	}
	until := time.Now().Add(grace)
	if old.ExpiresAt != nil && old.ExpiresAt.Before(until) {
		until = *old.ExpiresAt
	}
	return &until, h.tokenStore.UpdateTokenExpiry(ctx, old.TokenHash, &until)
}

// auditRotation records the rotation best-effort. Only display prefixes are
// written — never a hash or raw secret.
func (h *AuthHandler) auditRotation(r *http.Request, old, fresh *domain.AccessToken, grace time.Duration) {
	h.auditToken(r, auditActionTokenRotate, old, map[string]interface{}{
		"previousPrefix": old.TokenPrefix,
		"newPrefix":      fresh.TokenPrefix,
		"graceSeconds":   int(grace / time.Second),
		"rotatedBy":      auth.GetUser(r.Context()).ID,
	})
}

// auditToken records a token event best-effort against the token's owner,
// keyed by its display prefix — never a hash or raw secret.
func (h *AuthHandler) auditToken(r *http.Request, action string, tok *domain.AccessToken, details map[string]interface{}) {
	if h.auditLog == nil {
		return
	}
	encoded, _ := json.Marshal(details)
	now := time.Now()
	err := h.auditLog.LogAudit(r.Context(), &domain.AuditEntry{
		UserID:     tok.UserID,
		Action:     action,
		Resource:   auditResourceToken,
		ResourceID: tok.TokenPrefix,
		Details:    string(encoded),
		IPAddress:  clientIP(r),
		Timestamp:  &now,
	})
	if err != nil {
		log.Printf("WARN: audit %s for token %s: %v", action, tok.TokenPrefix, err)
	}
}
