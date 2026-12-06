package handler

import (
	"fmt"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const errWithCauseFormat = "%w: %v"

// FreshAuthProof is what a signed-in person shows again before a sensitive
// change: the password, and a code or recovery code when two-step sign-in is on.
type FreshAuthProof struct {
	Password     string
	Code         string
	RecoveryCode string
}

// recheckPassword asks a signed-in person for their password again before something a stolen session
// must not do alone (changing the second step, adding an SSH key). Guesses are counted before they are checked.
func (h *AuthHandler) recheckPassword(r *http.Request, user *domain.User, password string) error {
	// The same key sign-in counts under, so a stolen session gets no budget of its own to guess the password with.
	key := "user:" + user.ID + "@" + loginAddress(clientIP(r))
	ctx := r.Context()
	taken, err := h.loginGuard.Attempt(ctx, key)
	if err != nil {
		// A password that cannot be counted is not checked: guesses must stay bounded.
		return fmt.Errorf(errWithCauseFormat, errMFAUnavailable, err)
	}
	if !taken.Allowed {
		return errMFALocked
	}
	matched, err := verifyPassword(password, user.PasswordHash, loginAddress(clientIP(r)))
	if err != nil {
		if refundErr := h.loginGuard.Refund(ctx, key, taken); refundErr != nil {
			log.Printf("ERROR: refund password attempt: %v", refundErr)
		}
		return err
	}
	if !matched {
		return errMFAPassword
	}
	if err := h.loginGuard.Succeeded(ctx, key); err != nil {
		log.Printf("ERROR: clear password attempts: %v", err)
	}
	return nil
}

// Reauthenticate proves the signed-in person again: the password always, and
// the second step when the account has it on. The sealed secret is read before
// anything is counted, and the code is looked at only after the password is right.
func (h *StudioMFAHandler) Reauthenticate(r *http.Request, user *domain.User, proof FreshAuthProof) error {
	if proof.Password == "" {
		return errMFAPassword
	}
	ctx := r.Context()
	factor, err := h.store.StudioMFA(ctx, user.ID)
	if err != nil {
		return err
	}
	body := codeBody{Code: proof.Code, RecoveryCode: proof.RecoveryCode}
	secret := ""
	if factor.Enrolled() {
		if secret, err = h.secretFor(user.ID, body); err != nil {
			return err
		}
	}
	if err := h.auth.recheckPassword(r, user, proof.Password); err != nil {
		return err
	}
	if !factor.Enrolled() {
		return nil
	}
	if body.Code == "" && body.RecoveryCode == "" {
		return errMFACode
	}
	return h.checkSecondFactor(ctx, r, user.ID, body, secret, h.now())
}

// RefuseReauth answers a failed Reauthenticate on a route reached signed in.
func (h *StudioMFAHandler) RefuseReauth(w http.ResponseWriter, err error) {
	h.refuseInSession(w, err)
}
