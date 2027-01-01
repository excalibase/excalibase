package handler

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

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

// errPasswordLocked is a re-check refused because the address or the account is over its failed-password budget.
var errPasswordLocked = fmt.Errorf("%w: too many wrong passwords", errMFALocked)

// recheckPassword asks a signed-in person for their password again before something a stolen session
// must not do alone (changing the second step, adding an SSH key). It counts under the same two keys
// sign-in does, the address and the account, so a stolen session gets no budget of its own and changing
// address for every guess buys nothing. Guesses are counted before they are checked.
func (h *AuthHandler) recheckPassword(r *http.Request, user *domain.User, password string) error {
	ctx := r.Context()
	guardKey := "user:" + user.ID
	attempt := &signInAttempt{guardKey: guardKey, known: true, addressKey: guardKey + "@" + loginAddress(clientIP(r))}
	delay, err := h.countRecheck(ctx, attempt)
	if err != nil {
		return err
	}
	if err := h.sleep(ctx, delay); err != nil {
		return err
	}
	matched, err := verifyPassword(ctx, password, user.PasswordHash, loginAddress(clientIP(r)))
	if err != nil {
		h.refundAttempt(ctx, attempt)
		return err
	}
	if !matched {
		return errMFAPassword
	}
	h.forgetAttempts(ctx, attempt)
	return nil
}

// countRecheck takes one guess from the address budget and one from the account's, and says how long
// the guess waits. A guess that cannot be counted is not checked: guesses must stay bounded.
func (h *AuthHandler) countRecheck(ctx context.Context, attempt *signInAttempt) (time.Duration, error) {
	var err error
	if attempt.guard, err = h.loginGuard.Attempt(ctx, attempt.addressKey); err != nil {
		return 0, fmt.Errorf(errWithCauseFormat, errMFAUnavailable, err)
	}
	if !attempt.guard.Allowed {
		return 0, errPasswordLocked
	}
	delay, slow, err := h.accountSlowdown.Begin(ctx, attempt.guardKey, true)
	if err != nil {
		if refundErr := h.loginGuard.Refund(ctx, attempt.addressKey, attempt.guard); refundErr != nil {
			log.Printf("ERROR: refund password attempt: %v", refundErr)
		}
		return 0, fmt.Errorf(errWithCauseFormat, errMFAUnavailable, err)
	}
	attempt.slow = slow
	if !slow.Allowed {
		return 0, errPasswordLocked
	}
	return delay, nil
}

// passwordlessReader says whether an account is marked as holding no password.
type passwordlessReader interface {
	StudioPasswordless(ctx context.Context, userID string) (bool, error)
}

// SetPasswordless wires the no-password mark. Without it every account is asked for its password.
func (h *StudioMFAHandler) SetPasswordless(marks passwordlessReader) { h.passwordless = marks }

// ConfirmsByEmail reports whether the account is marked as holding no password,
// so what it adds is confirmed through its mailbox instead.
func (h *StudioMFAHandler) ConfirmsByEmail(ctx context.Context, userID string) (bool, error) {
	if h.passwordless == nil {
		return false, nil
	}
	return h.passwordless.StudioPasswordless(ctx, userID)
}

// Reauthenticate proves the signed-in person again: the password always, and
// the second step when the account has it on. The sealed secret is read before
// anything is counted, and the code is looked at only after the password is right.
// An account marked as holding no password is not asked for one; it answers
// true, and the caller must then confirm through the account's mailbox.
func (h *StudioMFAHandler) Reauthenticate(r *http.Request, user *domain.User, proof FreshAuthProof) (bool, error) {
	ctx := r.Context()
	byEmail, err := h.ConfirmsByEmail(ctx, user.ID)
	if err != nil {
		return false, err
	}
	if !byEmail && proof.Password == "" {
		return false, errMFAPassword
	}
	factor, err := h.store.StudioMFA(ctx, user.ID)
	if err != nil {
		return false, err
	}
	body := codeBody{Code: proof.Code, RecoveryCode: proof.RecoveryCode}
	secret := ""
	if factor.Enrolled() {
		if secret, err = h.secretFor(user.ID, body); err != nil {
			return false, err
		}
	}
	if !byEmail {
		if err := h.auth.recheckPassword(r, user, proof.Password); err != nil {
			return false, err
		}
	}
	if err := h.recheckSecondStep(r, factor, body, secret); err != nil {
		return false, err
	}
	return byEmail, nil
}

// recheckSecondStep asks for a code when the account has the second step on.
func (h *StudioMFAHandler) recheckSecondStep(r *http.Request, factor *domain.StudioMFA, body codeBody, secret string) error {
	if !factor.Enrolled() {
		return nil
	}
	if body.Code == "" && body.RecoveryCode == "" {
		return errMFACode
	}
	return h.checkSessionFactor(r.Context(), r, factor.UserID, body, secret, h.now())
}

// RefuseReauth answers a failed Reauthenticate on a route reached signed in.
func (h *StudioMFAHandler) RefuseReauth(w http.ResponseWriter, err error) {
	h.refuseInSession(w, err)
}
