package handler

import (
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
)

const errCodeKeyRevoked = "api_key_revoked"

// VerifyEndUser checks an app user's access token for projectID with the
// gates a function's verifyJwt uses, and returns the verified claims.
func (h *FunctionHandler) VerifyEndUser(token, projectID string) (jwt.MapClaims, error) {
	return h.verifyProjectClaims(token, projectID)
}

// SetRevokedKeys makes a token whose API key is on the list refused (EXC-1221).
func (h *FunctionHandler) SetRevokedKeys(list *revokedkeys.List) { h.revokedKeys = list }

// RevokedKeys is the list given to SetRevokedKeys.
func (h *FunctionHandler) RevokedKeys() *revokedkeys.List { return h.revokedKeys }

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
