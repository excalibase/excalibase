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
)

// Adding an SSH key (EXC-966) is two calls: ask for a challenge, then post the
// key with the challenge signed by it, the password again and, with two-step
// sign-in on, a code. Nothing about the key is looked at before the caller has
// proved who they are again.

const (
	// sshKeyBodyLimit holds a key line (8 KiB) and an armored signature (16 KiB) with room to spare.
	sshKeyBodyLimit         = 64 * 1024
	sshKeyInvalidBody       = "invalid request"
	auditActionSSHKeyAdd    = "ssh_key.add"
	auditActionSSHKeyRevoke = "ssh_key.revoke"
	auditActionSSHKeyRefuse = "ssh_key.add_refused"
)

type sshKeyAdder interface {
	CheckAdd(req sshkeys.AddRequest) error
	NewChallenge(ctx context.Context, userID, publicKey string) (*sshkeys.Challenge, error)
	Add(ctx context.Context, req sshkeys.AddRequest) (*sshkeys.Key, error)
	AddPending(ctx context.Context, req sshkeys.AddRequest) (*sshkeys.Key, string, error)
	Confirm(ctx context.Context, userID, token string) (*sshkeys.Key, error)
}

// freshAuth proves the signed-in person again before a key is added. An
// account with no password answers true: its add is confirmed by email.
type freshAuth interface {
	Reauthenticate(r *http.Request, user *domain.User, proof FreshAuthProof) (confirmByEmail bool, err error)
	ConfirmsByEmail(ctx context.Context, userID string) (bool, error)
	RefuseReauth(w http.ResponseWriter, err error)
}

// sshKeyNotifier tells the account holder a key was added or revoked.
type sshKeyNotifier interface {
	KeyChanged(user *domain.User, key *sshkeys.Key, added bool)
	CanConfirmByEmail() bool
	SendConfirmation(ctx context.Context, user *domain.User, key *sshkeys.Key, token string) error
}

// SetFreshAuth wires the password (and second step) check an add needs; without one every add is refused.
func (h *SSHKeysHandler) SetFreshAuth(fresh freshAuth) { h.fresh = fresh }

// SetConfirmLimit puts a limiter in front of the confirm route only.
func (h *SSHKeysHandler) SetConfirmLimit(limit func(http.Handler) http.Handler) {
	h.confirmLimit = limit
}

// SetNotifier wires the mail sent on add and revoke; nil sends nothing.
func (h *SSHKeysHandler) SetNotifier(notifier sshKeyNotifier) { h.notifier = notifier }

type sshKeyChallengeBody struct {
	PublicKey string `json:"publicKey"`
}

type sshKeyAddBody struct {
	PublicKey    string     `json:"publicKey"`
	Name         string     `json:"name"`
	Challenge    string     `json:"challenge"`
	Signature    string     `json:"signature"`
	Password     string     `json:"password"`
	Code         string     `json:"code"`
	RecoveryCode string     `json:"recoveryCode"`
	ExpiresAt    *time.Time `json:"expiresAt"`
	NoExpiry     bool       `json:"noExpiry"`
}

func decodeSSHKeyBody(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, sshKeyBodyLimit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		httpError(w, sshKeyInvalidBody, http.StatusBadRequest)
		return false
	}
	return true
}

func (h *SSHKeysHandler) challenge(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body sshKeyChallengeBody
	if !decodeSSHKeyBody(w, r, &body) {
		return
	}
	challenge, err := h.keys.NewChallenge(r.Context(), user.ID, body.PublicKey)
	if err != nil {
		writeSSHKeyAddError(w, "challenge", err)
		return
	}
	writeJSON(w, map[string]any{
		"challenge": challenge.Text, "namespace": domain.SSHKeyAddNamespace,
		"fingerprint": challenge.Fingerprint, jsonExpiresAt: challenge.ExpiresAt,
	})
}

func (h *SSHKeysHandler) add(w http.ResponseWriter, r *http.Request) {
	user := auth.GetUser(r.Context())
	if user == nil {
		httpError(w, sshKeyNoUser, http.StatusUnauthorized)
		return
	}
	var body sshKeyAddBody
	if !decodeSSHKeyBody(w, r, &body) {
		return
	}
	if h.fresh == nil {
		httpError(w, "adding SSH keys is unavailable", http.StatusServiceUnavailable)
		return
	}
	req := sshkeys.AddRequest{UserID: user.ID, PublicKey: body.PublicKey, Name: body.Name,
		Challenge: body.Challenge, Signature: body.Signature, ExpiresAt: body.ExpiresAt, NoExpiry: body.NoExpiry}
	// Before the password and the code: a typo must not spend a one-time code.
	if err := h.keys.CheckAdd(req); err != nil {
		writeSSHKeyAddError(w, "add", err)
		return
	}
	proof := FreshAuthProof{Password: body.Password, Code: body.Code, RecoveryCode: body.RecoveryCode}
	byEmail, err := h.fresh.Reauthenticate(r, user, proof)
	if err != nil {
		h.fresh.RefuseReauth(w, err)
		return
	}
	if byEmail {
		h.addByEmail(w, r, user, req)
		return
	}
	key, err := h.keys.Add(r.Context(), req)
	if err != nil {
		h.auditRefusedAdd(r, user.ID, err)
		writeSSHKeyAddError(w, "add", err)
		return
	}
	h.writeAdded(w, r, user, key)
}

// writeAdded audits, mails and answers a key that is now active.
func (h *SSHKeysHandler) writeAdded(w http.ResponseWriter, r *http.Request, user *domain.User, key *sshkeys.Key) {
	h.auditKey(r, auditActionSSHKeyAdd, user.ID, key)
	h.notify(user, key, true)
	writeJSONStatus(w, http.StatusCreated, viewOfSSHKey(key))
}

// writeSSHKeyAddError keeps every refusal about the key itself to the one
// uniform answer; only the caller's own typos and limits are said plainly.
func writeSSHKeyAddError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, sshkeys.ErrCannotAdd):
		httpError(w, sshkeys.ErrCannotAdd.Error(), http.StatusBadRequest)
	case errors.Is(err, domain.ErrInvalidSSHKey):
		httpError(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, domain.ErrSSHKeyLimit):
		httpError(w, err.Error(), http.StatusTooManyRequests)
	default:
		writeSSHKeyError(w, op, err)
	}
}

// auditRefusedAdd records that a proof of possession was refused: who and from
// where, and nothing of the key, the proof or the challenge.
func (h *SSHKeysHandler) auditRefusedAdd(r *http.Request, userID string, err error) {
	if h.audit == nil || !errors.Is(err, sshkeys.ErrCannotAdd) || errors.Is(err, sshkeys.ErrUnknownLink) {
		return
	}
	now := time.Now()
	entry := &domain.AuditEntry{Action: auditActionSSHKeyRefuse, Resource: sshKeyAuditResource, IPAddress: clientIP(r), Timestamp: &now, UserID: userID}
	if err := h.audit.LogAudit(r.Context(), entry); err != nil {
		log.Printf(auditFailureFormat, auditActionSSHKeyRefuse, userID, err)
	}
}

func (h *SSHKeysHandler) notify(user *domain.User, key *sshkeys.Key, added bool) {
	if h.notifier != nil {
		h.notifier.KeyChanged(user, key, added)
	}
}
