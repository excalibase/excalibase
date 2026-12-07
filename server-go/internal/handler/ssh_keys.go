package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/go-chi/chi/v5"
)

// The caller's own SSH keys (EXC-966): listed and revoked here, used at the
// bastion. Every call is scoped to the signed-in user inside the store, so a
// key id alone reaches nothing, and no answer carries key material.

const (
	sshKeyAuditResource = "ssh_key"
	sshKeyIDParam       = "keyId"
	sshKeyIDRoute       = "/{" + sshKeyIDParam + "}"
	sshKeyNoUser        = "unauthenticated"
)

type sshKeyService interface {
	sshKeyAdder
	List(ctx context.Context, userID string) ([]*sshkeys.Key, error)
	Revoke(ctx context.Context, userID, id string) (*sshkeys.Key, error)
}

// SSHKeysHandler serves /api/auth/ssh-keys.
type SSHKeysHandler struct {
	keys     sshKeyService
	audit    auditWriter
	fresh    freshAuth
	notifier sshKeyNotifier
	// confirmLimit bounds guesses at a confirmation token; nil adds none.
	confirmLimit func(http.Handler) http.Handler
}

func NewSSHKeysHandler(keys sshKeyService) *SSHKeysHandler { return &SSHKeysHandler{keys: keys} }

// SetAuditLog records keys added and revoked; nil records nothing.
func (h *SSHKeysHandler) SetAuditLog(audit auditWriter) { h.audit = audit }

// Routes mounts under /api/auth/ssh-keys, which carries the session-only gate.
func (h *SSHKeysHandler) Routes(r chi.Router) {
	r.Get("/", h.list)
	r.Post("/", h.add)
	r.Post("/challenge", h.challenge)
	confirm := r
	if h.confirmLimit != nil {
		confirm = r.With(h.confirmLimit)
	}
	confirm.Post("/confirm", h.confirm)
	r.Delete(sshKeyIDRoute, h.revoke)
}

type sshKeyView struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Algorithm   string     `json:"algorithm"`
	Fingerprint string     `json:"fingerprint"`
	CreatedAt   time.Time  `json:"createdAt"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty"`
	LastUsedAt  *time.Time `json:"lastUsedAt,omitempty"`
	LastUsedIP  string     `json:"lastUsedIp,omitempty"`
}

func viewOfSSHKey(key *sshkeys.Key) sshKeyView {
	return sshKeyView{ID: key.ID, Name: key.Name, Algorithm: key.Algorithm, Fingerprint: key.Fingerprint,
		CreatedAt: key.CreatedAt, ExpiresAt: key.ExpiresAt, LastUsedAt: key.LastUsedAt, LastUsedIP: key.LastUsedIP}
}

func (h *SSHKeysHandler) list(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	keys, err := h.keys.List(r.Context(), user.ID)
	if err != nil {
		writeSSHKeyError(w, "list", err)
		return
	}
	views := make([]sshKeyView, 0, len(keys))
	for _, key := range keys {
		views = append(views, viewOfSSHKey(key))
	}
	writeJSON(w, map[string]any{"keys": views, "addConfirmation": h.addConfirmation(r, user.ID)})
}

func (h *SSHKeysHandler) revoke(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	id := chi.URLParam(r, sshKeyIDParam)
	if !sshkeys.ValidID(id) {
		httpError(w, "invalid keyId", http.StatusBadRequest)
		return
	}
	key, err := h.keys.Revoke(r.Context(), user.ID, id)
	if err != nil {
		writeSSHKeyError(w, "revoke", err)
		return
	}
	h.auditKey(r, auditActionSSHKeyRevoke, user.ID, key)
	h.notify(user, key, false)
	w.WriteHeader(http.StatusNoContent)
}

func writeSSHKeyError(w http.ResponseWriter, op string, err error) {
	if errors.Is(err, sshkeys.ErrNotFound) {
		httpError(w, "ssh key not found", http.StatusNotFound)
		return
	}
	log.Printf("ssh keys %s: %v", op, err)
	httpError(w, "the SSH keys could not be read or changed", http.StatusInternalServerError)
}

// auditKey records a key added or revoked by its fingerprint, never its key material or its name.
func (h *SSHKeysHandler) auditKey(r *http.Request, action, userID string, key *sshkeys.Key) {
	if h.audit == nil {
		return
	}
	details, _ := json.Marshal(map[string]string{"fingerprint": key.Fingerprint, "algorithm": key.Algorithm})
	now := time.Now()
	entry := &domain.AuditEntry{
		Action: action, Resource: sshKeyAuditResource, ResourceID: key.ID,
		Details: string(details), IPAddress: clientIP(r), Timestamp: &now, UserID: userID,
	}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, action, key.ID, err)
	}
}
