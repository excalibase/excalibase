package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/totp"
)

// twoStepStatus is GET /api/auth/mfa's answer; the count is there only while the second step is on.
type twoStepStatus struct {
	Enabled           bool `json:"enabled"`
	RecoveryCodesLeft *int `json:"recoveryCodesLeft,omitempty"`
}

const msgMFANotOn = "two-step sign-in is not on"

// RegenerateRecoveryCodes serves POST /api/auth/mfa/recovery-codes (EXC-990): the password and a code
// from the app buy a fresh set of recovery codes, shown this once; every old code dies with the swap.
// A recovery code is not accepted as the proof: whoever holds one leftover code must not be able to
// mint ten more.
func (h *StudioMFAHandler) RegenerateRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	body, ok := decodeCodeBody(w, r)
	if !ok {
		return
	}
	if body.Code == "" || body.RecoveryCode != "" {
		httpError(w, "a code from your authenticator app is required", http.StatusBadRequest)
		return
	}
	ctx, user := r.Context(), auth.GetUser(r.Context())
	factor, err := h.store.StudioMFA(ctx, user.ID)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if !factor.Enrolled() {
		httpError(w, msgMFANotOn, http.StatusConflict)
		return
	}
	if err := h.proveWithAppCode(r, body); err != nil {
		h.refuseInSession(w, err)
		return
	}
	codes, err := totp.NewRecoveryCodes(studioMFARecoveryN)
	if err != nil {
		h.refuse(w, err)
		return
	}
	if err := h.store.ReplaceStudioRecoveryCodes(ctx, user.ID, hashRecoveryCodes(user.ID, codes)); err != nil {
		if errors.Is(err, storage.ErrStudioMFANotEnrolled) {
			httpError(w, msgMFANotOn, http.StatusConflict)
			return
		}
		h.refuse(w, err)
		return
	}
	h.auditEntry(r, user.ID, auditActionStudioMFARegenerate, user.ID)
	writeJSON(w, map[string]any{"recoveryCodes": codes})
}

// proveWithAppCode checks the password, then the app code, the order Reauthenticate uses: the sealed
// secret is read before anything is counted.
func (h *StudioMFAHandler) proveWithAppCode(r *http.Request, body codeBody) error {
	user := auth.GetUser(r.Context())
	secret, err := h.readSecret(user.ID)
	if err != nil {
		return err
	}
	if err := h.auth.recheckPassword(r, user, body.Password); err != nil {
		return err
	}
	return h.checkSessionFactor(r.Context(), r, user.ID, codeBody{Code: body.Code}, secret, h.now())
}

// hashRecovery is totp.HashRecovery, slow on purpose. Only this package's tests replace it.
var hashRecovery = totp.HashRecovery

func hashRecoveryCodes(userID string, codes []string) []string {
	hashes := make([]string, len(codes))
	for i, code := range codes {
		hashes[i] = hashRecovery(userID, code)
	}
	return hashes
}
