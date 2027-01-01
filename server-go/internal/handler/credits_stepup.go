package handler

import (
	"errors"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	msgStepUpRequired  = "a current two-step code is required"
	msgStepUpUnchecked = "the two-step code cannot be checked"
)

// StepUpVerifier proves an admin's current two-step code. A nil verifier refuses every grant.
type StepUpVerifier interface {
	VerifyStepUp(r *http.Request, user *domain.User, code string) error
}

// SetStepUp wires the check every grant of credit asks for on top of the signed-in session.
func (h *CreditsHandler) SetStepUp(verifier StepUpVerifier) { h.stepUp = verifier }

// VerifyStepUp proves the signed-in person's current authenticator code against their enrolled factor. The
// code is counted like a sign-in guess and spent: the same code, or an older one, is refused after it
// worked once. A recovery code is not a step-up code.
func (m *StudioMFAHandler) VerifyStepUp(r *http.Request, user *domain.User, code string) error {
	if code == "" {
		return errMFACode
	}
	ctx := r.Context()
	factor, err := m.store.StudioMFA(ctx, user.ID)
	if err != nil {
		return err
	}
	if !factor.Enrolled() {
		return errMFANotEnrolled
	}
	secret, err := m.readSecret(user.ID)
	if err != nil {
		return err
	}
	return m.checkSessionFactor(ctx, r, user.ID, codeBody{Code: code}, secret, m.now())
}

// requireStepUp checks the two-step code of a request that gives credit away, and answers 403 for a
// missing, wrong or used code. It reports whether the request may go on.
func (h *CreditsHandler) requireStepUp(w http.ResponseWriter, r *http.Request, user *domain.User, code string) bool {
	if h.stepUp == nil || user == nil {
		httpError(w, msgStepUpUnchecked, http.StatusForbidden)
		return false
	}
	err := h.stepUp.VerifyStepUp(r, user, code)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errMFACode), errors.Is(err, errMFANotEnrolled):
		httpError(w, msgStepUpRequired, http.StatusForbidden)
	case errors.Is(err, errMFALocked):
		w.Header().Set(headerRetryAfter, "900")
		httpError(w, "too many failed attempts; try again later", http.StatusTooManyRequests)
	default:
		creditsFailure(w, "check the two-step code", err)
	}
	return false
}
