package handler

import (
	"context"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

// One address may send this many wrong passwords per window, whatever accounts it
// names. Right passwords are never counted, so an office behind one address is not
// held to a number of sign-ins (EXC-1419). The auth service has the same limit.
const (
	wrongPasswordsPerAddress = 100
	wrongPasswordWindow      = 10 * time.Minute
)

// One account may open this many sessions with its password per window from one
// address: each is kept for hours, so a script with the right password must not
// open them freely. Counted per address so that a stranger who has the password
// never uses up the owner's sign-ins from another.
const (
	rightSignInsPerAccount = 30
	rightSignInWindow      = time.Minute
)

func newRightSignInLimit(counter ratelimit.Counter) *ratelimit.Limiter {
	return ratelimit.NewLimiter(counter, "signin-right", rightSignInsPerAccount, rightSignInWindow)
}

// mayOpenSession counts a right password against its account at the caller's
// address and answers the refusal past the limit. Only who sent the right
// password is ever told: without the limit they would get past this step, to a
// session or to the second step where that is on.
func (h *AuthHandler) mayOpenSession(w http.ResponseWriter, r *http.Request, userID string) bool {
	res, err := h.rightByAccount.Take(r.Context(), userID+"@"+loginAddress(clientIP(r)))
	if err != nil {
		writeAttemptsUnavailable(w, err)
		return false
	}
	if !res.Allowed {
		retry := h.rightByAccount.RetryAfter(res, time.Now())
		w.Header().Set(headerRetryAfter, strconv.Itoa(int(retry.Seconds())))
		httpError(w, msgTooManySessions, http.StatusTooManyRequests)
		return false
	}
	return true
}

const msgTooManySignIns = "too many failed sign-in attempts; try again later"

func writeTooManySignIns(w http.ResponseWriter) {
	w.Header().Set(headerRetryAfter, strconv.Itoa(int(defaultLoginWindow.Seconds())))
	httpError(w, msgTooManySignIns, http.StatusTooManyRequests)
}

const msgTooManySessions = "too many sign-ins; try again shortly"

func newWrongPasswordLimit(counter ratelimit.Counter) *ratelimit.Limiter {
	return ratelimit.NewLimiter(counter, "signin-wrong", wrongPasswordsPerAddress, wrongPasswordWindow)
}

// mayGuess answers the refusal when the address has used up its wrong passwords,
// or when that cannot be read, and says whether the sign-in may go on.
func (h *AuthHandler) mayGuess(w http.ResponseWriter, r *http.Request, address string) bool {
	res, err := h.wrongByAddress.Peek(r.Context(), address)
	if err != nil {
		writeAttemptsUnavailable(w, err)
		return false
	}
	if !res.Allowed {
		retry := h.wrongByAddress.RetryAfter(res, time.Now())
		w.Header().Set(headerRetryAfter, strconv.Itoa(int(retry.Seconds())))
		httpError(w, msgTooManySignIns, http.StatusTooManyRequests)
		return false
	}
	return true
}

// countWrong counts a wrong password, or an unknown name, against the address. A
// caller that has hung up still pays for the guess.
func (h *AuthHandler) countWrong(ctx context.Context, address string) {
	if _, err := h.wrongByAddress.Take(context.WithoutCancel(ctx), address); err != nil {
		log.Printf("ERROR: count wrong password: %v", err)
	}
}
