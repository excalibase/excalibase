package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// emergencyConfirmation is the word an operator must send to expire every
// access token at once.
const emergencyConfirmation = "expire-access-tokens"

// The operation names the audit line and the error log carry.
const (
	opStatus    = statusKey
	opPromote   = "promote"
	opStage     = "stage"
	statusRoute = "/" + opStatus
)

// SigningKeyRing is the rotation the platform admin drives; *vault.SigningKeys is the real one.
type SigningKeyRing interface {
	Stage() error
	Promote() error
	Retire() error
	Emergency() error
	MirrorLegacy() error
	Status() (vault.RingStatus, error)
}

// AuthPodKeys is the key ids one auth pod serves, as asked of that pod directly.
type AuthPodKeys struct {
	Pod   string   `json:"pod"`
	Kids  []string `json:"kids,omitempty"`
	Error string   `json:"error,omitempty"`
	// Unexpected are the key ids this pod serves that the ring no longer holds: it still trusts a retired key.
	Unexpected []string `json:"unexpected,omitempty"`
}

// signingKeyStatus is the ring status plus what each auth pod serves right now.
type signingKeyStatus struct {
	vault.RingStatus
	AuthPods []AuthPodKeys `json:"authPods,omitempty"`
	Warnings []string      `json:"warnings,omitempty"`
}

const (
	auditActionPrefix   = "signing_key."
	auditResourceSigKey = "signing_key"
	sigKeyDone          = "done"
	auditKeyOutcome     = "outcome"
	sigKeyRefused       = "refused"
	opRetire            = "retire"
	opEmergency         = "emergency"
	opMirrorLegacy      = "mirror-legacy"
)

// AdminSigningKeysHandler rotates the platform's token-signing key (EXC-17).
// Platform admin session only; the response carries key ids and times, never key material.
type AdminSigningKeysHandler struct {
	ring SigningKeyRing
	// served reports an error unless EVERY auth pod publishes the key id; nil skips the check.
	served func(ctx context.Context, kid string) error
	// pods lists what each auth pod serves, for the status; nil lists none.
	pods  func(ctx context.Context) []AuthPodKeys
	audit auditWriter
	// notify tells auth to reload its keys now; nil means the timer alone does.
	notify func(ctx context.Context) error
	// After a change that drops a key, the answer waits up to settleFor, asking every pod each settleEvery,
	// for the pods to stop serving it.
	settleFor, settleEvery time.Duration
}

const (
	defaultSettleFor   = 15 * time.Second
	defaultSettleEvery = 500 * time.Millisecond
)

// WithNotify sets the signal sent after every change, so auth reloads at once instead of on its timer.
func (h *AdminSigningKeysHandler) WithNotify(notify func(ctx context.Context) error) *AdminSigningKeysHandler {
	h.notify = notify
	return h
}

func NewAdminSigningKeysHandler(ring SigningKeyRing, served func(ctx context.Context, kid string) error, audit auditWriter) *AdminSigningKeysHandler {
	return &AdminSigningKeysHandler{ring: ring, served: served, audit: audit, settleFor: defaultSettleFor, settleEvery: defaultSettleEvery}
}

// WithAuthPods sets how the status asks each auth pod which keys it serves.
func (h *AdminSigningKeysHandler) WithAuthPods(pods func(ctx context.Context) []AuthPodKeys) *AdminSigningKeysHandler {
	h.pods = pods
	return h
}

// Routes mounts under /api/admin/signing-key behind the console's gates.
func (h *AdminSigningKeysHandler) Routes(r chi.Router) {
	r.Use(auth.RequirePermission(auth.PermManageOrgs))
	r.Use(requireSession)
	h.routes(r)
}

func (h *AdminSigningKeysHandler) routes(r chi.Router) {
	r.Get(statusRoute, h.Status)
	r.Post("/"+opStage, h.Stage)
	r.Post("/"+opPromote, h.Promote)
	r.Post("/"+opRetire, h.run(opRetire, h.ring.Retire))
	r.Post("/"+opEmergency, h.Emergency)
	r.Post("/"+opMirrorLegacy, h.run(opMirrorLegacy, h.ring.MirrorLegacy))
}

func (h *AdminSigningKeysHandler) Status(w http.ResponseWriter, r *http.Request) {
	status, err := h.ring.Status()
	if err != nil {
		signingKeyFailure(w, opStatus, err)
		return
	}
	writeJSON(w, h.withPods(r.Context(), status))
}

// settledPods is the status after a change that dropped a key: it asks every pod again until none serves a key
// outside the ring or the deadline passes, and only then warns, because the pods reload within about a second.
func (h *AdminSigningKeysHandler) settledPods(ctx context.Context, status vault.RingStatus) signingKeyStatus {
	out := signingKeyStatus{RingStatus: status}
	if h.pods == nil {
		return out
	}
	started := time.Now()
	deadline := started.Add(h.settleFor)
	for {
		out.AuthPods, out.Warnings = flagRetiredKeys(h.pods(ctx), status)
		if len(out.Warnings) == 0 || !time.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(h.settleEvery):
		}
	}
	for _, warning := range out.Warnings {
		log.Printf("ERROR: signing key: %s after %s", warning, time.Since(started).Round(time.Millisecond))
	}
	return out
}

func (h *AdminSigningKeysHandler) withPods(ctx context.Context, status vault.RingStatus) signingKeyStatus {
	out := signingKeyStatus{RingStatus: status}
	if h.pods != nil {
		out.AuthPods, out.Warnings = flagRetiredKeys(h.pods(ctx), status)
		for _, warning := range out.Warnings {
			log.Printf("WARN: signing key: %s", warning)
		}
	}
	return out
}

// flagRetiredKeys marks each pod's key ids that the ring does not hold, and says so in a warning per pod.
func flagRetiredKeys(pods []AuthPodKeys, status vault.RingStatus) ([]AuthPodKeys, []string) {
	held := map[string]bool{status.Current.KID: true}
	if status.Staged != nil {
		held[status.Staged.KID] = true
	}
	if status.Previous != nil {
		held[status.Previous.KID] = true
	}
	var warnings []string
	flagged := make([]AuthPodKeys, 0, len(pods))
	for _, pod := range pods {
		for _, kid := range pod.Kids {
			if !held[kid] {
				pod.Unexpected = append(pod.Unexpected, kid)
			}
		}
		if len(pod.Unexpected) > 0 {
			warnings = append(warnings, fmt.Sprintf("auth pod %s still serves %s, which the ring no longer holds: it has not reloaded", pod.Pod, strings.Join(pod.Unexpected, ", ")))
		}
		flagged = append(flagged, pod)
	}
	return flagged, warnings
}

// Stage waits for every auth pod to serve thumbprint key ids, so a rolled-back auth cannot meet a key it does not know.
func (h *AdminSigningKeysHandler) Stage(w http.ResponseWriter, r *http.Request) {
	status, err := h.ring.Status()
	if err != nil {
		h.fail(w, r, opStage, err)
		return
	}
	if !h.authServes(w, r, opStage, status.Current.KID) {
		return
	}
	h.run(opStage, h.ring.Stage)(w, r)
}

// Promote waits for every auth pod to publish the staged key, so every verifier can know it before it signs.
func (h *AdminSigningKeysHandler) Promote(w http.ResponseWriter, r *http.Request) {
	status, err := h.ring.Status()
	if err != nil {
		h.fail(w, r, opPromote, err)
		return
	}
	if status.Staged == nil {
		h.fail(w, r, opPromote, vault.ErrNothingStaged)
		return
	}
	if !h.authServes(w, r, opPromote, status.Staged.KID) {
		return
	}
	h.run(opPromote, h.ring.Promote)(w, r)
}

// Emergency drops every key but a new one: every access token stops verifying; clients refresh unseen.
func (h *AdminSigningKeysHandler) Emergency(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil || body.Confirm != emergencyConfirmation {
		h.record(r, opEmergency, sigKeyRefused, "missing confirmation")
		httpError(w, `send {"confirm":"`+emergencyConfirmation+`"}: this expires every access token at once`, http.StatusBadRequest)
		return
	}
	h.run(opEmergency, h.ring.Emergency)(w, r)
}

func (h *AdminSigningKeysHandler) authServes(w http.ResponseWriter, r *http.Request, op, kid string) bool {
	if h.served == nil {
		return true
	}
	if err := h.served(r.Context(), kid); err != nil {
		log.Printf("signing key: auth does not serve %s yet: %v", kid, err)
		h.record(r, op, sigKeyRefused, "auth does not serve the key on every pod")
		httpError(w, "the auth service does not publish that key on every pod yet; retry once every auth pod runs the new version", http.StatusConflict)
		return false
	}
	return true
}

// run does the operation, audits it, and only then reads the status for the answer.
func (h *AdminSigningKeysHandler) run(op string, do func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := do(); err != nil {
			if errors.Is(err, vault.ErrLegacyNotMirrored) {
				// The ring is already rotated: auth must hear it and the audit must say it happened.
				h.record(r, op, sigKeyDone, "legacy leaves not mirrored; run mirror-legacy")
				h.signal(r.Context(), op)
				signingKeyFailure(w, op, err)
				return
			}
			h.fail(w, r, op, err)
			return
		}
		h.record(r, op, sigKeyDone, "")
		h.signal(r.Context(), op)
		status, err := h.ring.Status()
		if err != nil {
			signingKeyFailure(w, op, err)
			return
		}
		log.Printf("AUDIT signing key %s by %s from %s: current=%s", op, consoleActor(r).ID, consoleActor(r).IP, status.Current.KID)
		if op == opEmergency || op == opRetire {
			writeJSON(w, h.settledPods(r.Context(), status))
			return
		}
		writeJSON(w, h.withPods(r.Context(), status))
	}
}

// signal is best effort: the change is already stored and auth reloads on its timer anyway.
func (h *AdminSigningKeysHandler) signal(ctx context.Context, op string) {
	if h.notify == nil {
		return
	}
	if err := h.notify(ctx); err != nil {
		log.Printf("WARN: signing key %s: auth was not told to reload, its timer will pick it up: %v", op, err)
	}
}

// fail audits a refused or failed attempt, then answers it.
func (h *AdminSigningKeysHandler) fail(w http.ResponseWriter, r *http.Request, op string, err error) {
	if isSigningKeyRefusal(err) {
		h.record(r, op, sigKeyRefused, err.Error())
	} else {
		h.record(r, op, reasonFailed, "internal error; see the server log")
	}
	signingKeyFailure(w, op, err)
}

// record writes one row to the admin audit log. A store that cannot take the row is logged and the
// operation stands: rotation must stay possible while the audit store is down.
func (h *AdminSigningKeysHandler) record(r *http.Request, op, outcome, reason string) {
	if h.audit == nil {
		return
	}
	actor := consoleActor(r)
	details, _ := json.Marshal(map[string]string{auditKeyOutcome: outcome, "op": op, "reason": reason})
	now := time.Now()
	entry := &domain.AuditEntry{
		UserID: actor.ID, Action: auditActionPrefix + op, Resource: auditResourceSigKey,
		Details: string(details), IPAddress: actor.IP, Timestamp: &now,
	}
	if err := h.audit.LogAudit(context.WithoutCancel(r.Context()), entry); err != nil {
		log.Printf("ERROR: audit signing key %s: %v", op, err)
	}
}

// signingKeyRefusals are the guards that answer 409: the operator did something out of order.
var signingKeyRefusals = []error{vault.ErrAlreadyStaged, vault.ErrNothingStaged, vault.ErrPublishWindowOpen,
	vault.ErrPreviousStillLive, vault.ErrNoPrevious, vault.ErrRetireTooEarly, vault.ErrRingChanged, vault.ErrLegacyStale}

func isSigningKeyRefusal(err error) bool {
	for _, refusal := range signingKeyRefusals {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

func signingKeyFailure(w http.ResponseWriter, op string, err error) {
	for _, refusal := range signingKeyRefusals {
		if errors.Is(err, refusal) {
			httpError(w, refusal.Error(), http.StatusConflict)
			return
		}
	}
	if errors.Is(err, vault.ErrLegacyNotMirrored) {
		httpError(w, vault.ErrLegacyNotMirrored.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("ERROR: signing key %s: %v", op, err)
	httpError(w, "signing key request failed", http.StatusInternalServerError)
}
