package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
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
	Status() (vault.RingStatus, error)
}

// AdminSigningKeysHandler rotates the platform's token-signing key (EXC-17).
// Platform admin session only; the response carries key ids and times, never key material.
type AdminSigningKeysHandler struct {
	ring SigningKeyRing
	// served reports an error unless the auth service publishes the key id; nil skips the check.
	served func(ctx context.Context, kid string) error
}

func NewAdminSigningKeysHandler(ring SigningKeyRing, served func(ctx context.Context, kid string) error) *AdminSigningKeysHandler {
	return &AdminSigningKeysHandler{ring: ring, served: served}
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
	r.Post("/retire", h.run("retire", h.ring.Retire))
	r.Post("/emergency", h.Emergency)
}

func (h *AdminSigningKeysHandler) Status(w http.ResponseWriter, _ *http.Request) {
	status, err := h.ring.Status()
	if err != nil {
		signingKeyFailure(w, opStatus, err)
		return
	}
	writeJSON(w, status)
}

// Stage waits for auth to serve thumbprint key ids, so a rolled-back auth cannot meet a key it does not know.
func (h *AdminSigningKeysHandler) Stage(w http.ResponseWriter, r *http.Request) {
	status, err := h.ring.Status()
	if err != nil {
		signingKeyFailure(w, opStage, err)
		return
	}
	if !h.authServes(w, r, status.Current.KID) {
		return
	}
	h.run(opStage, h.ring.Stage)(w, r)
}

// Promote waits for auth to publish the staged key, so every verifier can know it before it signs.
func (h *AdminSigningKeysHandler) Promote(w http.ResponseWriter, r *http.Request) {
	status, err := h.ring.Status()
	if err != nil {
		signingKeyFailure(w, opPromote, err)
		return
	}
	if status.Staged == nil {
		signingKeyFailure(w, opPromote, vault.ErrNothingStaged)
		return
	}
	if !h.authServes(w, r, status.Staged.KID) {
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
		httpError(w, `send {"confirm":"`+emergencyConfirmation+`"}: this expires every access token at once`, http.StatusBadRequest)
		return
	}
	h.run("emergency", h.ring.Emergency)(w, r)
}

func (h *AdminSigningKeysHandler) authServes(w http.ResponseWriter, r *http.Request, kid string) bool {
	if h.served == nil {
		return true
	}
	if err := h.served(r.Context(), kid); err != nil {
		log.Printf("signing key: auth does not serve %s yet: %v", kid, err)
		httpError(w, "the auth service does not publish that key yet; retry once every auth pod runs the new version", http.StatusConflict)
		return false
	}
	return true
}

func (h *AdminSigningKeysHandler) run(op string, do func() error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := do(); err != nil {
			signingKeyFailure(w, op, err)
			return
		}
		status, err := h.ring.Status()
		if err != nil {
			signingKeyFailure(w, op, err)
			return
		}
		log.Printf("AUDIT signing key %s by %s from %s: current=%s", op, consoleActor(r).ID, consoleActor(r).IP, status.Current.KID)
		writeJSON(w, status)
	}
}

// signingKeyRefusals are the guards that answer 409: the operator did something out of order.
var signingKeyRefusals = []error{vault.ErrAlreadyStaged, vault.ErrNothingStaged, vault.ErrPublishWindowOpen,
	vault.ErrPreviousStillLive, vault.ErrNoPrevious, vault.ErrRetireTooEarly, vault.ErrRingChanged}

func signingKeyFailure(w http.ResponseWriter, op string, err error) {
	for _, refusal := range signingKeyRefusals {
		if errors.Is(err, refusal) {
			httpError(w, refusal.Error(), http.StatusConflict)
			return
		}
	}
	log.Printf("ERROR: signing key %s: %v", op, err)
	httpError(w, "signing key request failed", http.StatusInternalServerError)
}
