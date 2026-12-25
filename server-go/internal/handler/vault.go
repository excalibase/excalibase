package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/features"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/pkg/kmsseal"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
)

const (
	errVaultSealed    = "vault is sealed"
	errSecretNotFound = "secret not found"
)

var errDocumentRecordUnservable = errors.New("the document record is not servable")

type VaultHandler struct {
	v *vault.Vault
	// instances and orgs resolve the project a secret path names against the
	// caller. main.go always wires both; without them there is no way to bind
	// the read, so every project secret is refused rather than served.
	instances storage.InstanceStore
	orgs      storage.OrgStore
	// servingGuard withholds a suspended owner's project credentials (EXC-845); nil allows all.
	servingGuard *orgguard.Guard
	// kms, when set, wraps the unseal share at init so the plaintext never
	// leaves this process (EXC-485).
	kms      kmsseal.Encrypter
	kmsKeyID string
	// unsealProvider is reported on /status so Studio can say how this
	// vault is opened (EXC-579).
	unsealProvider string
	// audit records every key-material call; lifecycleLimit bounds how often
	// one address may make them. Both optional; main.go wires both.
	audit          auditWriter
	lifecycleLimit func(http.Handler) http.Handler
	// flags are the dark-feature switches; nil reads as all off.
	flags features.Flags
}

// SetFeatures gives the handler the dark-feature switches it consults.
func (h *VaultHandler) SetFeatures(flags features.Flags) { h.flags = flags }

// SetUnsealProvider names how this vault is unsealed (awskms, manual, plaintext).
func (h *VaultHandler) SetUnsealProvider(provider string) { h.unsealProvider = provider }

// SetAuditLog records init, unseal, seal and rekey calls — never a share.
func (h *VaultHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// SetLifecycleRateLimit bounds init, unseal, seal and rekey per address.
func (h *VaultHandler) SetLifecycleRateLimit(limit func(http.Handler) http.Handler) {
	h.lifecycleLimit = limit
}

// auditLifecycle writes one key-material event. Details carry counts and
// outcomes only: a share in the audit log would be a second copy of the key.
func (h *VaultHandler) auditLifecycle(r *http.Request, action string, details map[string]interface{}) {
	callerID := ""
	if user := auth.GetUser(r.Context()); user != nil {
		callerID = user.ID
		if user.IsService() {
			details = maps.Clone(details)
			if details == nil {
				details = map[string]interface{}{}
			}
			details["account"] = user.Username
		}
	}
	log.Printf("INFO: %s caller=%s ip=%s outcome=%v", action, callerID, clientIP(r), details["outcome"])
	if h.audit == nil {
		return
	}
	encoded, _ := json.Marshal(details)
	now := time.Now()
	if err := h.audit.LogAudit(r.Context(), &domain.AuditEntry{
		UserID:    callerID,
		Action:    action,
		Resource:  "vault",
		Details:   string(encoded),
		IPAddress: clientIP(r),
		Timestamp: &now,
	}); err != nil {
		log.Printf("WARN: audit %s: %v", action, err)
	}
}

func NewVaultHandler(v *vault.Vault) *VaultHandler {
	return &VaultHandler{v: v}
}

// SetInstanceStore wires the project lookup the secret route consults before
// handing out a project's credentials.
func (h *VaultHandler) SetInstanceStore(s storage.InstanceStore) { h.instances = s }

// SetServingGuard makes the secret route withhold a suspended owner's project
// credentials, so the engine and the auth service cannot open its database (EXC-845).
func (h *VaultHandler) SetServingGuard(guard *orgguard.Guard) { h.servingGuard = guard }

// SetUnsealKMS makes init return the unseal share only as a KMS ciphertext
// under keyID, and refuses rekey, whose plaintext shares would orphan the
// stored ciphertext.
func (h *VaultHandler) SetUnsealKMS(enc kmsseal.Encrypter, keyID string) {
	h.kms = enc
	h.kmsKeyID = keyID
}

// SetOrgStore wires the membership lookup the project binding on secret reads
// consults.
func (h *VaultHandler) SetOrgStore(s storage.OrgStore) { h.orgs = s }

// vaultProjectPrefix is the path every project's secrets are filed under.
const (
	vaultProjectPrefix  = "projects/"
	credentialsPath     = "/credentials/"
	appCredentialPath   = credentialsPath + "excalibase_app"
	roleAdminCredential = "admin"
)

// projectIDForSecret returns the project a secret path belongs to, or "" for
// a path that is not a project's (pki/…, backup/…).
func projectIDForSecret(path string) string {
	rest, ok := strings.CutPrefix(path, vaultProjectPrefix)
	if !ok {
		return ""
	}
	id, _, found := strings.Cut(rest, "/")
	if !found {
		return ""
	}
	return id
}

// projectIDForSecretPrefix is projectIDForSecret for a LIST prefix, where
// "projects/p1" names one project rather than being an incomplete path.
// "projects/" and "" name every project, so they resolve to "".
func projectIDForSecretPrefix(prefix string) string {
	rest, ok := strings.CutPrefix(prefix, vaultProjectPrefix)
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	return id
}

// refuseSecretOfUnservableProject answers 404 when the secret belongs to a
// project the platform must not serve. 404 rather than 409 on purpose: the
// callers here are services (svc-auth, svc-graphql) fetching tenant database
// credentials, and the only correct reaction is to treat the project as
// absent and stop serving it — not to retry.
//
// The lookup costs one indexed read by primary key, and these services hold
// the result on a cache TTL rather than fetching per request, so this is not
// on a per-request hot path.
// projectStateHeader qualifies a 404 the engine would otherwise read as "no such project".
const (
	projectStateHeader    = "X-Excalibase-Project-State"
	projectStateRestoring = "restoring"
)

// isDatabaseLogin reports whether path is one of the database logins the
// platform files for a project; other secrets under credentials/ (JWT keys)
// are not the database's.
func isDatabaseLogin(path, projectID string) bool {
	switch strings.TrimPrefix(path, "projects/"+projectID+"/credentials/") {
	case roleAdminCredential, "auth_admin", "excalibase_app", domain.DocumentRecordCredential, "cdc_watcher", "excalibase_scheduler",
		pgroles.RuntimeRole, pgroles.ReaderRole:
		return true
	}
	return false
}

func (h *VaultHandler) refuseSecretOfUnservableProject(ctx context.Context, w http.ResponseWriter, path string) bool {
	if h.instances == nil {
		return false
	}
	projectID := projectIDForSecret(path)
	if projectID == "" {
		return false
	}
	inst, err := h.instances.FindByProjectID(projectID)
	if err != nil {
		httpError(w, errSecretNotFound, http.StatusNotFound)
		return true
	}
	if inst == nil || domain.IsNotServable(inst.Status) {
		// Still a 404, which every caller acts on; the header tells the engine the project is coming back
		// (EXC-1252). Only a caller authorizeSecretRead admitted gets this far.
		if inst != nil && inst.Status == string(domain.StatusRestoring) && inst.CurrentStep != domain.RestoreStepRestoreStopped &&
			isDatabaseLogin(path, projectID) {
			w.Header().Set(projectStateHeader, projectStateRestoring)
		}
		httpError(w, errSecretNotFound, http.StatusNotFound)
		return true
	}
	if err := h.servingGuard.CheckServingFresh(ctx, projectID); err != nil {
		if errors.Is(err, orgguard.ErrOrgSuspended) {
			httpError(w, errSecretNotFound, http.StatusNotFound)
		} else {
			log.Printf("ERROR: suspension check for secret of %s: %v", projectID, err)
			httpError(w, "project standing unavailable", http.StatusServiceUnavailable)
		}
		return true
	}
	// A project created without a database has no database credentials
	// (EXC-426). The engine and auth pass the 409 on as the project's state
	// rather than treating the project as unknown.
	if inst.NoDatabase && isDatabaseLogin(path, projectID) {
		httpError(w, domain.ErrNoDatabase.Error(), http.StatusConflict)
		return true
	}
	// A paused project's database is shut down. 423 tells the engine to say so
	// rather than fail to connect (EXC-832).
	if inst.Status == string(domain.StatusPaused) && isDatabaseLogin(path, projectID) {
		httpError(w, "project is paused", http.StatusLocked)
		return true
	}
	return false
}

// authorizeSecretRead binds a human caller's read to the project the secret
// path names and records that it happened. view_credentials answers what the
// caller's ROLE is, not which tenant they have anything to do with, so on its
// own it let any platform reader pull every tenant's database password
// (EXC-418) — and it cannot be repaired with another platform permission,
// because the only two roles holding view_credentials hold every read
// permission there is. The binding is the ordinary project resolution the rest
// of the platform uses, so platform_admin keeps the one documented bypass and
// platform_operator must be a member of the project's org like anyone else.
//
// Capability tokens are untouched: the gate above the route already names the
// one secret their service may read, and narrowing them here would break the
// principals that fetch tenant credentials for a living. They are still
// audited — they are the bulk of all reads.
func (h *VaultHandler) authorizeSecretRead(w http.ResponseWriter, r *http.Request, path string) bool {
	ctx := r.Context()
	token := auth.GetToken(ctx)
	user := auth.GetUser(ctx)
	if user == nil {
		httpError(w, "auth required", http.StatusUnauthorized)
		return false
	}
	projectID := projectIDForSecret(path)
	if !auth.IsCapabilityToken(token) && projectID != "" && !h.callerMaySeeProject(ctx, user, token, projectID) {
		httpError(w, errSecretNotFound, http.StatusNotFound)
		return false
	}
	logVaultAccess("vault.secret.read", user.ID, projectID, path)
	return true
}

// authorizeSecretList binds a prefix listing. A prefix under one project is
// that project's read; a prefix that spans projects is an inventory of every
// tenant the platform hosts, so it takes a platform admin on a session or an
// unrestricted token — the same bar the routes that mint platform-wide
// authority are held to. No capability token reaches this route — the
// capability gate names no listing — so there is no service exception here.
func (h *VaultHandler) authorizeSecretList(w http.ResponseWriter, r *http.Request, prefix string) bool {
	ctx := r.Context()
	token := auth.GetToken(ctx)
	user := auth.GetUser(ctx)
	if user == nil {
		httpError(w, "auth required", http.StatusUnauthorized)
		return false
	}
	projectID := projectIDForSecretPrefix(prefix)
	switch {
	case projectID == "":
		if !auth.HasPermission(user.Role, auth.PermManageUsers) || !auth.IsUnrestrictedCredential(token) {
			httpError(w, "insufficient permissions", http.StatusForbidden)
			return false
		}
	case !h.callerMaySeeProject(ctx, user, token, projectID):
		httpError(w, errSecretNotFound, http.StatusNotFound)
		return false
	}
	logVaultAccess("vault.secret.list", user.ID, projectID, prefix)
	return true
}

// callerMaySeeProject answers whether this caller reaches projectID, using the
// same resolution every other project-bound route runs. Without the stores
// there is no way to answer, so the door stays shut.
func (h *VaultHandler) callerMaySeeProject(ctx context.Context, user *domain.User, token *domain.AccessToken, projectID string) bool {
	if h.instances == nil || h.orgs == nil {
		return false
	}
	return custommw.ResolveProjectAccess(ctx, user, token, projectID, h.instances, h.orgs) != nil
}

// logVaultAccess records who reached which secret or prefix. The value is
// never logged — the point of the line is attribution, and a log that carries
// the credential is a second copy of it.
func logVaultAccess(event, callerID, projectID, path string) {
	log.Printf("INFO: %s caller=%s project=%s path=%s", event, callerID, projectID, path)
}

func (h *VaultHandler) Routes(r chi.Router) {
	// Public read-only routes. /status backs the first-run setup UI (which polls
	// it before any user exists) and the PKI public key is public by design.
	r.Get("/status", h.Status)
	r.Get("/pki/public-key", h.GetPublicKey)

	// Auth-required routes. Beyond authentication, every secret-touching route
	// requires PermViewCredentials — a platform-level permission held by
	// platform_admin / platform_operator (and the provisioning PAT the GraphQL
	// engine + internal services authenticate with) but NOT by a normal
	// dashboard tenant ("user") or platform_viewer.
	//
	// init / unseal / rekey / seal are lifecycle operations that create or
	// consume the master key material: /init returns the unseal shares, so an
	// unauthenticated caller who reaches it first owns the vault (SEC-C1). Like
	// HashiCorp Vault, these require an operator credential. The bootstrap Job
	// registers the first admin, logs in for a PAT, then calls these with that
	// PAT (PAT auth is validated against the platform DB, so it works even while
	// the vault is sealed) — and the setup UI registers the admin before the
	// vault steps for the same reason.
	r.Group(func(r chi.Router) {
		r.Use(auth.RequireAuth)
		r.Use(auth.RequirePermission(auth.PermViewCredentials))
		// PermViewCredentials asks what the caller's role is, not what their
		// credential was narrowed to, so an operator's project-bound PAT
		// satisfied it and could seal, rekey or overwrite platform-wide key
		// material. Reads stay open — the service principals fetch one named
		// secret with a capability token (EXC-395).
		//
		// The one exception is a capability token granted the exact lifecycle
		// call: the bootstrap Job's svc-bootstrap token initializes the vault
		// (vault:init) without an admin session (EXC-485).
		r.Use(custommw.UnlessGrantedCapability(auth.RequireUnrestrictedCredentialForWrites))
		r.Group(func(r chi.Router) {
			if h.lifecycleLimit != nil {
				r.Use(h.lifecycleLimit)
			}
			r.Post("/init", h.Init)
			r.Post("/unseal", h.Unseal)
			r.Post("/seal", h.Seal)
			r.Post("/rekey", h.Rekey)
		})
		r.Get("/secrets-list", h.ListSecrets)
		r.Delete("/secrets-list", h.DeletePrefix)
		r.Route("/secrets", func(r chi.Router) {
			// A human read-only PAT must not carry a tenant password out (EXC-543).
			r.With(auth.RequireWriteCapableForSecrets).Get("/*", h.GetSecret)
			r.Put("/*", h.PutSecret)
			r.Delete("/*", h.DeleteSecret)
		})
	})
}

// canReadVaultDetails: a platform admin, or a capability token granted vault:status (the bootstrap Job's).
func canReadVaultDetails(r *http.Request) bool {
	if user := auth.GetUser(r.Context()); user != nil && auth.HasPermission(user.Role, auth.PermManageOrgs) {
		return true
	}
	token := auth.GetToken(r.Context())
	return auth.IsCapabilityToken(token) && auth.TokenGrants(token, auth.VaultStatusCapability())
}

func (h *VaultHandler) Status(w http.ResponseWriter, r *http.Request) {
	s := h.v.Status()
	// Anyone but a platform admin is told the seal state, nothing more; while the vault is sealed nobody can sign in,
	// so then Studio also learns the unseal KIND (manual, awskms, ...) to know which unseal screen to show.
	status := map[string]interface{}{keyInitialized: s.Initialized, keySealed: s.Sealed}
	details := canReadVaultDetails(r)
	// How the vault is unsealed is the operator's: only a screen that cannot work without it learns it, the
	// setup of a vault not yet initialized and the unseal page of a sealed one (EXC-1070).
	if details || !s.Initialized || s.Sealed {
		status[keyUnsealProvider] = h.unsealProvider
	}
	if !details {
		writeJSON(w, status)
		return
	}
	maps.Copy(status, map[string]interface{}{
		keyThreshold: s.Threshold,
		keyShares:    s.Shares,
		keyProgress:  s.Progress,
		"type":       s.Type,
		// The bootstrap Job checks this before init on a KMS install, so a
		// provisioning not using KMS never hands out a plaintext share (EXC-485).
		"kmsUnseal": h.kms != nil,
	})
	writeJSON(w, status)
}

const (
	keyInitialized = "initialized"
	keySealed      = "sealed"
	keyThreshold   = "threshold"
	keyShares      = "shares"
	keyProgress    = "progress"

	keyUnsealProvider = "unsealProvider"
)

func (h *VaultHandler) Init(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Shares    int `json:"shares"`
		Threshold int `json:"threshold"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}
	if body.Shares < 1 {
		body.Shares = 5
	}
	if body.Threshold < 1 {
		body.Threshold = 3
	}

	if h.kms != nil {
		h.initWrapped(w, r, body.Shares, body.Threshold)
		return
	}
	result, err := h.v.Init(body.Shares, body.Threshold)
	if err != nil {
		h.auditLifecycle(r, "vault.init", map[string]interface{}{"outcome": "refused"})
		httpError(w, safeError(err), http.StatusBadRequest)
		return
	}
	h.auditLifecycle(r, "vault.init", map[string]interface{}{
		"outcome": "initialized", "shares": len(result.Shares), "threshold": result.Threshold,
	})

	writeJSON(w, map[string]interface{}{
		"shares":    result.Shares,
		"threshold": result.Threshold,
	})
}

// initWrapped initializes a KMS-unsealed vault. Boot unseals from exactly one
// ciphertext, so only a 1-of-1 split is accepted, and the response carries
// the wrapped share alone.
func (h *VaultHandler) initWrapped(w http.ResponseWriter, r *http.Request, shares, threshold int) {
	if shares != 1 || threshold != 1 {
		httpError(w, "a KMS-unsealed vault is initialized with one share and threshold 1", http.StatusBadRequest)
		return
	}
	if h.v.Initialized() {
		httpError(w, safeError(vault.ErrAlreadyInit), http.StatusBadRequest)
		return
	}
	result, err := h.v.InitWrapped(1, 1, kmsseal.ShareWrapper(r.Context(), h.kms, h.kmsKeyID))
	if errors.Is(err, vault.ErrAlreadyInit) {
		httpError(w, safeError(err), http.StatusBadRequest)
		return
	}
	if err != nil {
		log.Printf("ERROR: vault init under KMS: %v", err)
		httpError(w, "vault init failed: the unseal key could not be encrypted with KMS", http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]interface{}{
		"shares":        []string{},
		"wrappedShares": result.Shares,
		"threshold":     result.Threshold,
	})
}

func (h *VaultHandler) Unseal(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Share string `json:"share"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}

	progress, err := h.v.Unseal(body.Share)
	if err != nil {
		h.auditLifecycle(r, "vault.unseal", map[string]interface{}{"outcome": "refused"})
		httpError(w, safeError(err), http.StatusBadRequest)
		return
	}
	outcome := "accepted"
	if progress.Done {
		outcome = "unsealed"
	}
	h.auditLifecycle(r, "vault.unseal", map[string]interface{}{
		"outcome": outcome, "progress": progress.Progress, "threshold": progress.Threshold,
	})

	writeJSON(w, map[string]interface{}{
		"sealed":    !progress.Done,
		"progress":  progress.Progress,
		"threshold": progress.Threshold,
	})
}

func (h *VaultHandler) Seal(w http.ResponseWriter, r *http.Request) {
	h.v.Seal()
	h.auditLifecycle(r, "vault.seal", map[string]interface{}{"outcome": "sealed"})
	writeJSON(w, map[string]interface{}{"sealed": true})
}

func (h *VaultHandler) Rekey(w http.ResponseWriter, r *http.Request) {
	if h.kms != nil {
		httpError(w, "rekey is not available while the unseal key is kept under KMS", http.StatusConflict)
		return
	}
	var body struct {
		Shares    int `json:"shares"`
		Threshold int `json:"threshold"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}

	result, err := h.v.Rekey(body.Shares, body.Threshold)
	if err != nil {
		h.auditLifecycle(r, "vault.rekey", map[string]interface{}{"outcome": "refused"})
		status := http.StatusBadRequest
		if errors.Is(err, vault.ErrBarrierChanged) {
			status = http.StatusConflict
		}
		httpError(w, safeError(err), status)
		return
	}
	h.auditLifecycle(r, "vault.rekey", map[string]interface{}{
		"outcome": "rekeyed", "shares": len(result.Shares), "threshold": result.Threshold,
	})

	writeJSON(w, map[string]interface{}{
		"shares":    result.Shares,
		"threshold": result.Threshold,
	})
}

func (h *VaultHandler) GetPublicKey(w http.ResponseWriter, r *http.Request) {
	pem, err := h.v.GetPublicKey()
	if err != nil {
		if errors.Is(err, vault.ErrSealed) {
			httpError(w, errVaultSealed, http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, vault.ErrNotFound) {
			httpError(w, "PKI not initialized", http.StatusNotFound)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"key": pem, "algorithm": "EC-P256"})
}

func (h *VaultHandler) ListSecrets(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	if !h.authorizeSecretList(w, r, prefix) {
		return
	}
	paths, err := h.v.List(prefix)
	if err != nil {
		if errors.Is(err, vault.ErrSealed) {
			httpError(w, errVaultSealed, http.StatusServiceUnavailable)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	if paths == nil {
		paths = []string{}
	}
	writeJSON(w, map[string]interface{}{"paths": paths})
}

func (h *VaultHandler) GetSecret(w http.ResponseWriter, r *http.Request) {
	path := extractSecretPath(r)
	if refuseSSHBastionSecretRead(w, r, path) || !h.authorizeSecretRead(w, r, path) {
		return
	}
	if h.refuseSecretOfUnservableProject(r.Context(), w, path) {
		return
	}
	data, err := h.v.Get(path)
	if err != nil {
		if errors.Is(err, vault.ErrSealed) {
			httpError(w, errVaultSealed, http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, vault.ErrNotFound) {
			httpError(w, errSecretNotFound, http.StatusNotFound)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	document, substituted, err := h.documentRecordInstead(r.Context(), path)
	if err != nil {
		log.Printf("WARN: document record of %s not servable: %v", projectIDForSecret(path), err)
		httpError(w, "the engine record of this project cannot be served", http.StatusServiceUnavailable)
		return
	}
	if substituted {
		data = document
	}
	writeJSON(w, data)
}

// documentRecordInstead is the engine's answer for a DocumentDB project's
// database login (EXC-930): its document record in place of the Postgres one,
// which the platform's own readers still use. Only a service principal is
// answered so, only while the feature is on, and only for a DocumentDB project.
// A project with no document record, or one with nothing declared yet, gets the record filed
// under the path asked for; a declared record that is unreadable or unservable
// is an error, never a fallback to the Postgres record.
func (h *VaultHandler) documentRecordInstead(ctx context.Context, path string) (map[string]string, bool, error) {
	projectID := projectIDForSecret(path)
	if projectID == "" || h.instances == nil || path != vaultProjectPrefix+projectID+appCredentialPath ||
		!auth.IsCapabilityToken(auth.GetToken(ctx)) {
		return nil, false, nil
	}
	inst, err := h.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, false, err
	}
	if inst == nil || !inst.DocumentDB {
		return nil, false, nil
	}
	record, err := h.v.Get(vaultProjectPrefix + projectID + credentialsPath + domain.DocumentRecordCredential)
	if errors.Is(err, vault.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !domain.HasDeclaredCollections(record[domain.CredentialCollectionsKey]) {
		return nil, false, nil
	}
	if !domain.DocumentRecordServable(record) {
		return nil, false, errDocumentRecordUnservable
	}
	return record, true, nil
}

func (h *VaultHandler) PutSecret(w http.ResponseWriter, r *http.Request) {
	path := extractSecretPath(r)
	if refuseSigningRing(w, vault.IsSigningRingPath(path)) {
		return
	}
	if refuseSSHBastionHostKeyChange(w, isSSHBastionSecret(path)) {
		return
	}
	var data map[string]string
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		httpError(w, errInvalidBody, http.StatusBadRequest)
		return
	}

	unlock, err := lockFunctionSecrets(r.Context(), path)
	if err != nil {
		answerSecretsLockFailure(w, err)
		return
	}
	defer unlock()
	written, err := putVaultSecret(h.v, path, data, r.Header.Get("If-None-Match") == "*")
	if err != nil {
		if errors.Is(err, vault.ErrSealed) {
			httpError(w, errVaultSealed, http.StatusServiceUnavailable)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	if !written {
		httpError(w, "a secret is already stored at this path", http.StatusPreconditionFailed)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

func (h *VaultHandler) DeleteSecret(w http.ResponseWriter, r *http.Request) {
	path := extractSecretPath(r)
	if refuseSigningRing(w, vault.IsSigningRingPath(path)) {
		return
	}
	if refuseSSHBastionHostKeyChange(w, isSSHBastionSecret(path)) {
		return
	}
	unlock, err := lockFunctionSecrets(r.Context(), path)
	if err != nil {
		answerSecretsLockFailure(w, err)
		return
	}
	defer unlock()
	if err := h.v.Delete(path); err != nil {
		if errors.Is(err, vault.ErrSealed) {
			httpError(w, errVaultSealed, http.StatusServiceUnavailable)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

// DeletePrefix removes every secret under ?prefix=... in one transaction.
// Empty prefix is rejected so we can't accidentally wipe the vault.
func (h *VaultHandler) DeletePrefix(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	if prefix == "" {
		httpError(w, "prefix is required", http.StatusBadRequest)
		return
	}
	if refuseSigningRing(w, vault.CoversSigningRing(prefix)) {
		return
	}
	if refuseSSHBastionHostKeyChange(w, coversSSHBastionHostKey(prefix)) {
		return
	}
	deleted, err := h.v.DeletePrefix(prefix)
	if err != nil {
		if errors.Is(err, vault.ErrSealed) {
			httpError(w, errVaultSealed, http.StatusServiceUnavailable)
			return
		}
		writePublicError(w, err, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"deleted": deleted})
}

// refuseSigningRing answers 403 when the request would change the signing-key ring outside its own routes,
// which check the rotation rules, write with compare-and-set and audit every step.
func refuseSigningRing(w http.ResponseWriter, touches bool) bool {
	if touches {
		httpError(w, "the signing-key ring is changed only through /api/admin/signing-key", http.StatusForbidden)
	}
	return touches
}

// lockFunctionSecrets takes the project's function-secrets lock when the path
// is that secret, so a write here cannot interleave with the store's set and
// delete on any replica (EXC-897, EXC-914). Any other path takes nothing.
func lockFunctionSecrets(ctx context.Context, path string) (func(), error) {
	if projectID, ok := edgefn.FunctionSecretsProject(path); ok {
		return edgefn.LockProjectSecrets(ctx, projectID)
	}
	return func() {
		// no lock was taken for this path, so there is nothing to release
	}, nil
}

// answerSecretsLockFailure tells the caller to retry when another change holds
// the project's secrets, and that the service is down when the lock cannot be asked.
func answerSecretsLockFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, edgefn.ErrSecretsBusy) {
		httpError(w, err.Error(), http.StatusConflict)
		return
	}
	log.Printf("ERROR: function secrets lock: %v", err)
	httpError(w, "function secrets are unavailable", http.StatusServiceUnavailable)
}

func extractSecretPath(r *http.Request) string {
	// chi wildcard gives us everything after /secrets/
	path := chi.URLParam(r, "*")
	path = strings.TrimPrefix(path, "/")
	return path
}

// putVaultSecret writes data; with ifAbsent (If-None-Match: *) only when nothing is
// stored at path, reporting false when the existing secret was kept.
func putVaultSecret(v *vault.Vault, path string, data map[string]string, ifAbsent bool) (bool, error) {
	if ifAbsent {
		return v.PutIfAbsent(path, data)
	}
	return true, v.Put(path, data)
}
