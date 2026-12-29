package handler

import (
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
)

const (
	errCodeKeyRevoked   = "api_key_revoked"
	errCodeSessionEnded = "session_ended"
)

// VerifyEndUser checks an app user's access token for projectID with the
// gates a function's verifyJwt uses, and returns the verified claims.
func (h *FunctionHandler) VerifyEndUser(token, projectID string) (jwt.MapClaims, error) {
	return h.verifyProjectClaims(token, projectID)
}

// SetRevokedKeys makes a token whose API key (EXC-1221) or sign-in (EXC-1325)
// is on the list refused.
func (h *FunctionHandler) SetRevokedKeys(list *revokedkeys.List) { h.revokedKeys = list }

// RevokedKeys is the list given to SetRevokedKeys.
func (h *FunctionHandler) RevokedKeys() *revokedkeys.List { return h.revokedKeys }

// checkListed refuses a token that is on the revoked list.
func (h *FunctionHandler) checkListed(claims jwt.MapClaims, projectID string) error {
	if err := h.checkAPIKey(claims, projectID); err != nil {
		return err
	}
	return h.checkSession(claims, projectID)
}

// checkAPIKey refuses the token of a revoked API key.
func (h *FunctionHandler) checkAPIKey(claims jwt.MapClaims, projectID string) error {
	keyID, _ := claims["keyId"].(float64)
	if h.revokedKeys == nil || keyID <= 0 {
		return nil
	}
	seconds, _ := claims["iat"].(float64)
	if h.revokedKeys.Revoked(projectID, int64(keyID), time.Unix(int64(seconds), 0)) {
		return &codedJWTError{code: errCodeKeyRevoked, reason: "the API key of this token has been revoked"}
	}
	return nil
}

// checkSession refuses the token of an app sign-in that is over. A token with no
// session id (an API key, an older sign-in service) is not asked about.
func (h *FunctionHandler) checkSession(claims jwt.MapClaims, projectID string) error {
	claim, _ := claims["session_id"].(string)
	id, err := uuid.Parse(claim)
	if h.revokedKeys == nil || err != nil {
		return nil
	}
	if h.revokedKeys.SessionEnded(projectID, id.String()) {
		return &codedJWTError{code: errCodeSessionEnded, reason: "this sign-in has ended"}
	}
	return nil
}
