package handler

import (
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// sessionMethodTwoStep names a session opened by the second step, after a password or a provider.
const sessionMethodTwoStep = "two-step"

// startSession issues a session-scope PAT and sets it as the session cookie.
// The 12h TTL bounds the blast radius of a leaked cookie; "session" scope
// tells it apart from long-lived CI tokens in the token list.
//
// Every sign-in path ends here, so this is where an account first becomes
// usable and gets its personal org. Without one no session is issued: the
// step is idempotent, and the next sign-in retries it.
//
// The session answers to nobody but the account that signed in: the stamps and maker of a stale
// cookie of another account on the same request are dropped.
//
// The token and the row the account page lists it by are written together (EXC-990): a session the
// person cannot see is one they cannot end, so a failed row fails the sign-in. method also names the token.
func (h *AuthHandler) startSession(r *http.Request, w http.ResponseWriter, user *domain.User, method string) (string, time.Time, error) {
	ctx := r.Context()
	if h.personalOrgs != nil {
		if err := auth.EnsurePersonalOrg(ctx, h.personalOrgs, user); err != nil {
			log.Printf("ERROR: personal organization for %s: %v", user.ID, err)
			return "", time.Time{}, err
		}
	}
	raw := auth.GenerateToken()
	now := time.Now()
	expiry := now.Add(sessionTokenTTL)
	token := &domain.AccessToken{
		TokenHash:   auth.HashToken(raw),
		TokenPrefix: auth.TokenPrefix(raw),
		UserID:      user.ID,
		Name:        method,
		Scopes:      auth.ScopeSession,
		CreatedAt:   &now,
		ExpiresAt:   &expiry,
	}
	if err := h.tokenStore.CreateSessionToken(auth.Stamp(credgen.WithoutCaller(ctx), user), token, sessionOrigin(r, method)); err != nil {
		return "", time.Time{}, err
	}
	writeSessionCookie(w, raw, expiry)
	return raw, expiry, nil
}
